// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/client_golang/prometheus/testutil"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/analytics/rightsizing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const rsClustersMetric = "acm_rightsizing_recommendation_managed_clusters"

// rsClustersExposition returns the 4 count series with counts, and 0 for every kind that counts leaves out.
func rsClustersExposition(counts map[string]int) string {
	var b strings.Builder
	b.WriteString("# HELP acm_rightsizing_recommendation_managed_clusters Number of managed clusters whose addon ManifestWork holds the right-sizing recommendation rule of a kind.\n")
	b.WriteString("# TYPE acm_rightsizing_recommendation_managed_clusters gauge\n")
	for _, kind := range []string{"namespace", "pod", "virtualization", "workload"} {
		fmt.Fprintf(&b, "acm_rightsizing_recommendation_managed_clusters{kind=%q} %d\n", kind, counts[kind])
	}
	return b.String()
}

// requireRSClusters collects once and requires the 4 count series with counts.
func requireRSClusters(t *testing.T, collector *RightSizingClustersCollector, counts map[string]int) {
	t.Helper()
	require.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(rsClustersExposition(counts)), rsClustersMetric))
}

// rsDeleting marks mw as being deleted. The finalizer keeps it, as the work agent's finalizer does.
func rsDeleting(mw *workv1.ManifestWork) *workv1.ManifestWork {
	now := metav1.Now()
	mw.DeletionTimestamp = &now
	mw.Finalizers = []string{workv1.ManifestWorkFinalizer}
	return mw
}

func rsManifest(t *testing.T, obj runtime.Object) workv1.Manifest {
	t.Helper()
	raw, err := json.Marshal(obj)
	require.NoError(t, err)
	return workv1.Manifest{RawExtension: runtime.RawExtension{Raw: raw}}
}

func rsRule(t *testing.T, namespace, name string) workv1.Manifest {
	t.Helper()
	return rsManifest(t, &prometheusv1.PrometheusRule{
		TypeMeta:   metav1.TypeMeta{APIVersion: "monitoring.coreos.com/v1", Kind: prometheusv1.PrometheusRuleKind},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
	})
}

func rsWork(namespace, name string, addonLabel bool, manifests ...workv1.Manifest) *workv1.ManifestWork {
	mw := &workv1.ManifestWork{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       workv1.ManifestWorkSpec{Workload: workv1.ManifestsTemplate{Manifests: manifests}},
	}
	if addonLabel {
		mw.Labels = map[string]string{addoncfg.LabelOCMAddonName: addoncfg.Name}
	}
	return mw
}

func rsCollector(t *testing.T, objs ...client.Object) *RightSizingClustersCollector {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, workv1.Install(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return NewRightSizingClustersCollector(c, logr.Discard())
}

func TestRightSizingClustersCollector_Counts(t *testing.T) {
	mon := rightsizing.MonitoringNamespace
	collector := rsCollector(t,
		// cluster-a: namespace and virtualization, split over two works, namespace listed twice
		rsWork("cluster-a", "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, mon, rightsizing.NamespacePrometheusRuleName)),
		rsWork("cluster-a", "addon-multicluster-observability-addon-deploy-1", true,
			rsRule(t, mon, rightsizing.VirtualizationPrometheusRuleName),
			rsRule(t, mon, rightsizing.NamespacePrometheusRuleName)),
		// cluster-b: namespace only
		rsWork("cluster-b", "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, mon, rightsizing.NamespacePrometheusRuleName)),
		// cluster-c: no right-sizing rule; other kinds with a rule name do not count
		rsWork("cluster-c", "addon-multicluster-observability-addon-deploy-0", true,
			rsManifest(t, &corev1.ConfigMap{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
				ObjectMeta: metav1.ObjectMeta{Name: rightsizing.PodPrometheusRuleName, Namespace: mon},
			}),
			rsManifest(t, &prometheusv1.ServiceMonitor{
				TypeMeta:   metav1.TypeMeta{APIVersion: "monitoring.coreos.com/v1", Kind: prometheusv1.ServiceMonitorsKind},
				ObjectMeta: metav1.ObjectMeta{Name: rightsizing.WorkloadPrometheusRuleName, Namespace: mon},
			}),
			rsManifest(t, &prometheusv1.PrometheusRule{
				TypeMeta:   metav1.TypeMeta{APIVersion: "monitoring.rhobs/v1", Kind: prometheusv1.PrometheusRuleKind},
				ObjectMeta: metav1.ObjectMeta{Name: rightsizing.VirtualizationPrometheusRuleName, Namespace: mon},
			})),
		// cluster-d: the rule in a work without the addon label does not count
		rsWork("cluster-d", "other-work", false,
			rsRule(t, mon, rightsizing.WorkloadPrometheusRuleName)),
		// cluster-e: the rule name in another namespace does not count
		rsWork("cluster-e", "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, "default", rightsizing.PodPrometheusRuleName)),
		// cluster-f, cluster-g, cluster-h: workload and pod; cluster-i: pod only. Every kind gets its own
		// count (namespace 2, virtualization 1, workload 3, pod 4), so mixed-up kind labels fail.
		rsWork("cluster-f", "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, mon, rightsizing.WorkloadPrometheusRuleName),
			rsRule(t, mon, rightsizing.PodPrometheusRuleName)),
		rsWork("cluster-g", "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, mon, rightsizing.WorkloadPrometheusRuleName),
			rsRule(t, mon, rightsizing.PodPrometheusRuleName)),
		rsWork("cluster-h", "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, mon, rightsizing.WorkloadPrometheusRuleName),
			rsRule(t, mon, rightsizing.PodPrometheusRuleName)),
		rsWork("cluster-i", "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, mon, rightsizing.PodPrometheusRuleName)),
		// cluster-j: its only work is being deleted, so it does not count
		rsDeleting(rsWork("cluster-j", "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, mon, rightsizing.NamespacePrometheusRuleName),
			rsRule(t, mon, rightsizing.PodPrometheusRuleName))),
	)

	expected := `
# HELP acm_rightsizing_recommendation_managed_clusters Number of managed clusters whose addon ManifestWork holds the right-sizing recommendation rule of a kind.
# TYPE acm_rightsizing_recommendation_managed_clusters gauge
acm_rightsizing_recommendation_managed_clusters{kind="namespace"} 2
acm_rightsizing_recommendation_managed_clusters{kind="pod"} 4
acm_rightsizing_recommendation_managed_clusters{kind="virtualization"} 1
acm_rightsizing_recommendation_managed_clusters{kind="workload"} 3
`
	require.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(expected), rsClustersMetric))
}

func TestRightSizingClustersCollector_NoWorksGivesFourZeros(t *testing.T) {
	collector := rsCollector(t)
	assert.Equal(t, 4, testutil.CollectAndCount(collector, rsClustersMetric))
	expected := `
# HELP acm_rightsizing_recommendation_managed_clusters Number of managed clusters whose addon ManifestWork holds the right-sizing recommendation rule of a kind.
# TYPE acm_rightsizing_recommendation_managed_clusters gauge
acm_rightsizing_recommendation_managed_clusters{kind="namespace"} 0
acm_rightsizing_recommendation_managed_clusters{kind="pod"} 0
acm_rightsizing_recommendation_managed_clusters{kind="virtualization"} 0
acm_rightsizing_recommendation_managed_clusters{kind="workload"} 0
`
	require.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(expected), rsClustersMetric))
}

func TestRightSizingClustersCollector_ListErrorEmitsNothing(t *testing.T) {
	// The scheme has no ManifestWork type, so List fails.
	c := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()
	collector := NewRightSizingClustersCollector(c, logr.Discard())
	assert.Equal(t, 0, testutil.CollectAndCount(collector, rsClustersMetric))
}

// unsyncedCacheReader fails List the way the cache does when the ManifestWork informer has not synced by the
// end of the List ctx, and records how much time that ctx had left.
type unsyncedCacheReader struct {
	client.Reader
	hasDeadline bool
	remaining   time.Duration
}

func (r *unsyncedCacheReader) List(ctx context.Context, _ client.ObjectList, _ ...client.ListOption) error {
	deadline, ok := ctx.Deadline()
	r.hasDeadline, r.remaining = ok, time.Until(deadline)
	return apierrors.NewTimeoutError("failed waiting for *v1.ManifestWork Informer to sync", 0)
}

func TestRightSizingClustersCollector_ListGivesUpWellBeforeTheScrapeTimeout(t *testing.T) {
	// Until the ManifestWork informer has synced, the cache List blocks until its ctx ends, and /metrics waits
	// for it. The MCO ServiceMonitor gives the whole scrape 10s, so the List must give up well before that.
	reader := &unsyncedCacheReader{}
	collector := NewRightSizingClustersCollector(reader, logr.Discard())
	assert.Equal(t, 0, testutil.CollectAndCount(collector, rsClustersMetric))
	require.True(t, reader.hasDeadline, "the List ctx has no deadline")
	assert.Positive(t, reader.remaining)
	assert.LessOrEqual(t, reader.remaining, 2*time.Second)
}

func TestRightSizingClustersCollector_DecodesAWorkAgainOnlyWhenItChanges(t *testing.T) {
	ctx := t.Context()
	mon := rightsizing.MonitoringNamespace
	work := rsWork("cluster-a", "addon-multicluster-observability-addon-deploy-0", true,
		rsRule(t, mon, rightsizing.NamespacePrometheusRuleName))
	work.UID, work.Generation = "uid-1", 1
	scheme := runtime.NewScheme()
	require.NoError(t, workv1.Install(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(work).Build()
	collector := NewRightSizingClustersCollector(c, logr.Discard())
	requireRSClusters(t, collector, map[string]int{"namespace": 1})

	setManifests := func(generation int64, manifests ...workv1.Manifest) {
		t.Helper()
		mw := &workv1.ManifestWork{}
		require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(work), mw))
		mw.Generation = generation
		mw.Spec.Workload.Manifests = manifests
		require.NoError(t, c.Update(ctx, mw))
	}

	// The API server bumps the generation on every spec change. With the generation left as it was, the
	// collector still reports the kinds it found before: it did not decode the work again.
	setManifests(1, rsRule(t, mon, rightsizing.PodPrometheusRuleName))
	requireRSClusters(t, collector, map[string]int{"namespace": 1})

	// A new generation: the collector decodes the work again.
	setManifests(2, rsRule(t, mon, rightsizing.PodPrometheusRuleName))
	requireRSClusters(t, collector, map[string]int{"pod": 1})

	// The work is recreated with the same name and generation: the new UID makes the collector decode it.
	require.NoError(t, c.Delete(ctx, work))
	recreated := rsWork("cluster-a", "addon-multicluster-observability-addon-deploy-0", true,
		rsRule(t, mon, rightsizing.VirtualizationPrometheusRuleName))
	recreated.UID, recreated.Generation = "uid-2", 2
	require.NoError(t, c.Create(ctx, recreated))
	requireRSClusters(t, collector, map[string]int{"virtualization": 1})

	// The work is gone: the cluster stops counting, and the collector forgets the work.
	require.NoError(t, c.Delete(ctx, recreated))
	requireRSClusters(t, collector, map[string]int{})
	assert.Empty(t, collector.works, "the collector still keeps a deleted work")
}

func TestRightSizingClustersCollector_ConcurrentScrapes(t *testing.T) {
	mon := rightsizing.MonitoringNamespace
	var works []client.Object
	for i := range 20 {
		works = append(works, rsWork(fmt.Sprintf("cluster-%02d", i), "addon-multicluster-observability-addon-deploy-0", true,
			rsRule(t, mon, rightsizing.WorkloadPrometheusRuleName)))
	}
	collector := rsCollector(t, works...)
	want := rsClustersExposition(map[string]int{"workload": 20})

	// Each Prometheus replica scrapes on its own, so Collect runs concurrently.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				assert.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(want), rsClustersMetric))
			}
		})
	}
	wg.Wait()
}
