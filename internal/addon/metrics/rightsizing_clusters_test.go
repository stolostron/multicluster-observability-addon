// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metrics

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/client_golang/prometheus/testutil"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/analytics/rightsizing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const rsClustersMetric = "acm_rightsizing_recommendation_managed_clusters"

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
	return &RightSizingClustersCollector{reader: c, log: logr.Discard()}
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
	)

	expected := `
# HELP acm_rightsizing_recommendation_managed_clusters Number of managed clusters whose addon ManifestWork holds the right-sizing recommendation rule of a kind.
# TYPE acm_rightsizing_recommendation_managed_clusters gauge
acm_rightsizing_recommendation_managed_clusters{kind="namespace"} 2
acm_rightsizing_recommendation_managed_clusters{kind="pod"} 0
acm_rightsizing_recommendation_managed_clusters{kind="virtualization"} 1
acm_rightsizing_recommendation_managed_clusters{kind="workload"} 0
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
	collector := &RightSizingClustersCollector{reader: c, log: logr.Discard()}
	assert.Equal(t, 0, testutil.CollectAndCount(collector, rsClustersMetric))
}
