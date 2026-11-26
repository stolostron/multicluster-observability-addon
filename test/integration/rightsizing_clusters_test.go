package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/client_golang/prometheus/testutil"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	addonmetrics "github.com/stolostron/multicluster-observability-addon/internal/addon/metrics"
	"github.com/stolostron/multicluster-observability-addon/internal/analytics/rightsizing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	workv1 "open-cluster-management.io/api/work/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// TestRightSizingClustersCollector_ManagerCache registers the collector the way main.go does, on a real
// manager cache, and reads the count from crmetrics.Registry, the registry the manager's /metrics serves.
// The real API server bumps the generation on a spec change, and keeps a work with a finalizer after its delete.
func TestRightSizingClustersCollector_ManagerCache(t *testing.T) {
	testEnv := SetupTestEnv(t)
	ctx := t.Context()
	testLogger := testr.New(t)

	mgr, err := ctrl.NewManager(testEnv.Cfg, ctrl.Options{
		Scheme: testEnv.Scheme,
		Cache:  NewTestCacheOptions(),
		Metrics: metricsserver.Options{
			BindAddress: "0",
		},
		Logger: testLogger,
	})
	require.NoError(t, err)
	// In MCOA the watcher's ManifestWork watch creates this informer.
	_, err = mgr.GetCache().GetInformer(ctx, &workv1.ManifestWork{})
	require.NoError(t, err)

	collector, err := addonmetrics.RegisterRightSizingClustersCollector(mgr.GetCache(), testLogger)
	require.NoError(t, err)
	t.Cleanup(func() { crmetrics.Registry.Unregister(collector) })

	mgrCtx, cancelMgr := context.WithCancel(ctx)
	mgrErrCh := make(chan error, 1)
	go func() {
		mgrErrCh <- mgr.Start(mgrCtx)
	}()
	t.Cleanup(func() {
		cancelMgr()
		select {
		case mgrErr := <-mgrErrCh:
			assert.NoError(t, mgrErr, "controller manager exited with unexpected error")
		case <-time.After(5 * time.Second):
			t.Error("timed out waiting for controller manager to shutdown")
		}
	})
	require.True(t, mgr.GetCache().WaitForCacheSync(ctx), "failed waiting for manager caches to sync")

	for _, ns := range []string{"cluster-a", "cluster-b"} {
		setupTestNamespace(ctx, t, testEnv.K8sClient, ns)
	}
	workA := rightSizingWork(t, "cluster-a", rightsizing.NamespacePrometheusRuleName, rightsizing.PodPrometheusRuleName)
	require.NoError(t, testEnv.K8sClient.Create(ctx, workA))
	workB := rightSizingWork(t, "cluster-b", rightsizing.PodPrometheusRuleName)
	// The finalizer stands in for the work agent's, so the delete below leaves the work in deletion.
	workB.Finalizers = []string{workv1.ManifestWorkFinalizer}
	require.NoError(t, testEnv.K8sClient.Create(ctx, workB))
	requireRightSizingClusters(t, map[string]int{"namespace": 1, "pod": 2})

	// A spec change: the API server bumps the generation, so the collector decodes the work again.
	require.NoError(t, testEnv.K8sClient.Get(ctx, client.ObjectKeyFromObject(workA), workA))
	workA.Spec.Workload.Manifests = rightSizingWork(t, "cluster-a", rightsizing.WorkloadPrometheusRuleName).Spec.Workload.Manifests
	require.NoError(t, testEnv.K8sClient.Update(ctx, workA))
	requireRightSizingClusters(t, map[string]int{"pod": 1, "workload": 1})

	// A work in deletion no longer counts.
	require.NoError(t, testEnv.K8sClient.Delete(ctx, workB))
	requireRightSizingClusters(t, map[string]int{"workload": 1})

	// Let the delete finish.
	require.NoError(t, testEnv.K8sClient.Get(ctx, client.ObjectKeyFromObject(workB), workB))
	workB.Finalizers = nil
	require.NoError(t, testEnv.K8sClient.Update(ctx, workB))
}

// rightSizingWork returns the cluster's addon ManifestWork, holding the right-sizing rules named ruleNames.
func rightSizingWork(t *testing.T, cluster string, ruleNames ...string) *workv1.ManifestWork {
	t.Helper()
	mw := &workv1.ManifestWork{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "addon-multicluster-observability-addon-deploy-0",
			Namespace: cluster,
			Labels:    map[string]string{addoncfg.LabelOCMAddonName: addoncfg.Name},
		},
	}
	for _, name := range ruleNames {
		raw, err := json.Marshal(&prometheusv1.PrometheusRule{
			TypeMeta:   metav1.TypeMeta{APIVersion: "monitoring.coreos.com/v1", Kind: prometheusv1.PrometheusRuleKind},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: rightsizing.MonitoringNamespace},
		})
		require.NoError(t, err)
		mw.Spec.Workload.Manifests = append(mw.Spec.Workload.Manifests, workv1.Manifest{RawExtension: runtime.RawExtension{Raw: raw}})
	}
	return mw
}

// requireRightSizingClusters waits until crmetrics.Registry holds the 4 count series with counts, and 0 for
// every kind that counts leaves out.
func requireRightSizingClusters(t *testing.T, counts map[string]int) {
	t.Helper()
	var expected strings.Builder
	expected.WriteString("# HELP acm_rightsizing_recommendation_managed_clusters Number of managed clusters whose addon ManifestWork holds the right-sizing recommendation rule of a kind.\n")
	expected.WriteString("# TYPE acm_rightsizing_recommendation_managed_clusters gauge\n")
	for _, kind := range []string{"namespace", "pod", "virtualization", "workload"} {
		fmt.Fprintf(&expected, "acm_rightsizing_recommendation_managed_clusters{kind=%q} %d\n", kind, counts[kind])
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.NoError(c, testutil.GatherAndCompare(crmetrics.Registry, strings.NewReader(expected.String()),
			"acm_rightsizing_recommendation_managed_clusters"))
	}, 15*time.Second, 200*time.Millisecond, "expected acm_rightsizing_recommendation_managed_clusters %v", counts)
}
