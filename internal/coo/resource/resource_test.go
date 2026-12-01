package resource

import (
	"maps"
	"slices"
	"testing"

	"github.com/go-logr/logr"
	operatorsv1 "github.com/operator-framework/api/pkg/operators/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	persesv1 "github.com/perses/perses-operator/api/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newTestScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = persesv1.AddToScheme(scheme)
	return scheme
}

func newDashboard(name, namespace string) *persesv1.PersesDashboard {
	return &persesv1.PersesDashboard{
		Name:      name,
		Namespace: namespace,
	}
}

func TestCleanupOrphanDashboards(t *testing.T) {
	knownNames := allPossibleDashboardNames()
	require.NotEmpty(t, knownNames, "allPossibleDashboardNames should return at least one name")

	var knownName string
	for name := range knownNames {
		knownName = name
		break
	}

	t.Run("deletes orphan dashboard with known name", func(t *testing.T) {
		orphan := newDashboard(knownName, addoncfg.InstallNamespace)
		fakeClient := fake.NewClientBuilder().WithScheme(newTestScheme()).
			WithObjects(orphan).Build()

		r := &HubResourceReconciler{
			Client: fakeClient,
			Logger: logr.Discard(),
		}

		err := r.cleanupOrphanDashboards(t.Context(), map[string]struct{}{})
		require.NoError(t, err)

		list := &persesv1.PersesDashboardList{}
		require.NoError(t, fakeClient.List(t.Context(), list, client.InNamespace(addoncfg.InstallNamespace)))
		assert.Empty(t, list.Items)
	})

	t.Run("preserves user-created dashboard with unknown name", func(t *testing.T) {
		userDashboard := newDashboard("my-custom-dashboard", addoncfg.InstallNamespace)
		fakeClient := fake.NewClientBuilder().WithScheme(newTestScheme()).
			WithObjects(userDashboard).Build()

		r := &HubResourceReconciler{
			Client: fakeClient,
			Logger: logr.Discard(),
		}

		err := r.cleanupOrphanDashboards(t.Context(), map[string]struct{}{})
		require.NoError(t, err)

		list := &persesv1.PersesDashboardList{}
		require.NoError(t, fakeClient.List(t.Context(), list, client.InNamespace(addoncfg.InstallNamespace)))
		assert.Len(t, list.Items, 1)
		assert.Equal(t, "my-custom-dashboard", list.Items[0].Name)
	})

	t.Run("preserves currently desired dashboard", func(t *testing.T) {
		desired := newDashboard(knownName, addoncfg.InstallNamespace)
		fakeClient := fake.NewClientBuilder().WithScheme(newTestScheme()).
			WithObjects(desired).Build()

		desiredNames := map[string]struct{}{
			addoncfg.InstallNamespace + "/" + knownName: {},
		}

		r := &HubResourceReconciler{
			Client: fakeClient,
			Logger: logr.Discard(),
		}

		err := r.cleanupOrphanDashboards(t.Context(), desiredNames)
		require.NoError(t, err)

		list := &persesv1.PersesDashboardList{}
		require.NoError(t, fakeClient.List(t.Context(), list, client.InNamespace(addoncfg.InstallNamespace)))
		assert.Len(t, list.Items, 1)
	})

	t.Run("cleans up across both namespaces", func(t *testing.T) {
		orphan1 := newDashboard(knownName, addoncfg.InstallNamespace)
		orphan2 := newDashboard(knownName, addoncfg.AnalyticsNamespace)
		fakeClient := fake.NewClientBuilder().WithScheme(newTestScheme()).
			WithObjects(orphan1, orphan2).Build()

		r := &HubResourceReconciler{
			Client: fakeClient,
			Logger: logr.Discard(),
		}

		err := r.cleanupOrphanDashboards(t.Context(), map[string]struct{}{})
		require.NoError(t, err)

		for _, ns := range []string{addoncfg.InstallNamespace, addoncfg.AnalyticsNamespace} {
			list := &persesv1.PersesDashboardList{}
			require.NoError(t, fakeClient.List(t.Context(), list, client.InNamespace(ns)))
			assert.Empty(t, list.Items, "namespace %s should be empty", ns)
		}
	})
}

func TestAllPossibleDashboardNames(t *testing.T) {
	names := allPossibleDashboardNames()
	assert.NotEmpty(t, names)

	second := allPossibleDashboardNames()
	assert.Equal(t, names, second, "should return the same set on subsequent calls")

	for _, name := range virtualizationDashboardNames {
		assert.Contains(t, names, name)
	}

	// The exact set is pinned on purpose: builders that fail are silently
	// skipped while the set is built, which drops their dashboards from the
	// orphan cleanup set and from the reconciler output. A fixed list makes
	// such a regression visible instead of only failing at runtime.
	assert.Equal(t, allDashboardNames, slices.Sorted(maps.Keys(names)))
}

// allDashboardNames is the exact, sorted set of dashboard names that every
// builder combined is expected to produce. Update it only when a dashboard is
// intentionally added, renamed, or removed.
var allDashboardNames = []string{
	"acm-alert-analysis",
	"acm-alerts-by-cluster",
	"acm-cluster-rsrc-use",
	"acm-clusters-by-alert",
	"acm-clusters-overview",
	"acm-hcp-overview",
	"acm-hcp-resources",
	"acm-incidents-overview",
	"acm-metrics-cardinality-cluster",
	"acm-metrics-cardinality-name",
	"acm-metrics-cardinality-overview",
	"acm-node-memory-overview",
	"acm-node-rsrc-use",
	"acm-openshift-virtualization-overview",
	"acm-openshift-virtualization-single-cluster-view",
	"acm-openshift-virtualization-single-vm-view",
	"acm-optimization-overview",
	"acm-rightsizing-openshift-virtualization",
	"acm-rightsizing-vm-overestimation",
	"acm-rightsizing-vm-underestimation",
	"acm-rs-namespace-overview",
	"acm-rs-pod-detail",
	"acm-rs-pod-overview",
	"acm-rs-workload-detail",
	"acm-rs-workload-overview",
	"acm-virtual-machines-by-time-in-status",
	"acm-virtual-machines-inventory",
	"acm-virtual-machines-service-level",
	"acm-virtual-machines-top-consumers",
	"acm-virtual-machines-utilization",
	"api-server-overview",
	"etcd-overview",
	"k8s-compute-resources-cluster",
	"k8s-compute-resources-namespace-pods",
	"k8s-compute-resources-namespace-workloads",
	"k8s-compute-resources-node-pods",
	"k8s-compute-resources-pod",
	"k8s-compute-resources-workload",
	"k8s-networking-cluster",
	"k8s-networking-namespace-pods",
	"k8s-networking-node",
	"k8s-networking-pod",
	"k8s-slo-api-server",
	"k8s-slo-api-server-cluster",
	"kubernetes-multi-cluster-resources-overview",
	"kubernetes-namespace-resources-overview",
	"kubernetes-node-resources-overview",
	"kubernetes-pod-resources-overview",
	"kubernetes-workload-ns-resources-overview",
	"kubernetes-workload-resources-overview",
	"thanos-compact-overview",
	"thanos-query-frontend-overview",
	"thanos-query-overview",
	"thanos-receive-overview",
	"thanos-ruler-overview",
	"thanos-store-overview",
}

// Dashboard names produced by the community-mixins Kubernetes and etcd mixins,
// which emit v1alpha2 PersesDashboards that runtimeObjectsToDashboardCRs
// converts to the v1alpha1 CRs applied on the hub.
var k8sMixinDashboardNames = []string{
	"api-server-overview",
	"etcd-overview",
	"kubernetes-multi-cluster-resources-overview",
	"kubernetes-namespace-resources-overview",
	"kubernetes-node-resources-overview",
	"kubernetes-pod-resources-overview",
	"kubernetes-workload-ns-resources-overview",
	"kubernetes-workload-resources-overview",
}

// Dashboard names produced by the community-mixins Thanos mixins.
var thanosMixinDashboardNames = []string{
	"thanos-compact-overview",
	"thanos-query-frontend-overview",
	"thanos-query-overview",
	"thanos-receive-overview",
	"thanos-ruler-overview",
	"thanos-store-overview",
}

func TestBuildK8sPersesDashboards(t *testing.T) {
	dashboards, err := buildK8sPersesDashboards()
	require.NoError(t, err)
	require.Len(t, dashboards, len(k8sMixinDashboardNames))

	names := make([]string, 0, len(dashboards))
	for _, db := range dashboards {
		names = append(names, db.Name)
		assert.Equal(t, addoncfg.InstallNamespace, db.Namespace)
		assert.Equal(t, "perses.dev/v1alpha1", db.APIVersion)
		assert.Equal(t, ManagedByLabelValue, db.Labels[addoncfg.ManagedByK8sLabelKey])
	}
	assert.ElementsMatch(t, k8sMixinDashboardNames, names)
}

func TestBuildThanosPersesDashboards(t *testing.T) {
	dashboards, err := buildThanosPersesDashboards()
	require.NoError(t, err)
	require.Len(t, dashboards, len(thanosMixinDashboardNames))

	names := make([]string, 0, len(dashboards))
	for _, db := range dashboards {
		names = append(names, db.Name)
		assert.Equal(t, addoncfg.InstallNamespace, db.Namespace)
		assert.Equal(t, "perses.dev/v1alpha1", db.APIVersion)
		assert.Equal(t, ManagedByLabelValue, db.Labels[addoncfg.ManagedByK8sLabelKey])
	}
	assert.ElementsMatch(t, thanosMixinDashboardNames, names)
}

var virtualizationDashboardNames = []string{
	"acm-virtual-machines-inventory",
	"acm-virtual-machines-utilization",
	"acm-virtual-machines-service-level",
	"acm-virtual-machines-by-time-in-status",
	"acm-node-memory-overview",
	"acm-openshift-virtualization-overview",
	"acm-openshift-virtualization-single-cluster-view",
	"acm-openshift-virtualization-single-vm-view",
	"acm-virtual-machines-top-consumers",
}

func TestBuildVirtualizationPersesDashboards(t *testing.T) {
	dashboards, err := buildVirtualizationPersesDashboards()
	require.NoError(t, err)
	require.Len(t, dashboards, len(virtualizationDashboardNames))

	byName := map[string]persesv1.PersesDashboard{}
	for _, db := range dashboards {
		byName[db.Name] = db
	}
	for _, name := range virtualizationDashboardNames {
		require.Contains(t, byName, name)
		db := byName[name]
		assert.Equal(t, addoncfg.InstallNamespace, db.Namespace)
		assert.Equal(t, ManagedByLabelValue, db.Labels[addoncfg.ManagedByK8sLabelKey])
	}
}

func TestBuildDesiredDashboardsIncludesVirtualizationWhenMetricsUIEnabled(t *testing.T) {
	reconciler := &HubResourceReconciler{
		Opts: addon.Options{
			Platform: addon.PlatformOptions{
				Metrics: addon.MetricsOptions{
					CollectionEnabled: true,
					UI:                addon.MetricsUIOptions{Enabled: true},
				},
			},
		},
	}

	dashboards := reconciler.buildDesiredDashboards(false, false)
	namespaces := map[string]string{}
	for _, db := range dashboards {
		namespaces[db.Name] = db.Namespace
	}
	for _, name := range virtualizationDashboardNames {
		require.Contains(t, namespaces, name)
		assert.Equal(t, addoncfg.InstallNamespace, namespaces[name])
	}
}

func TestBuildDesiredDashboardsOmitsVirtualizationWhenMetricsUIDisabled(t *testing.T) {
	reconciler := &HubResourceReconciler{}
	dashboards := reconciler.buildDesiredDashboards(false, false)
	names := map[string]struct{}{}
	for _, db := range dashboards {
		names[db.Name] = struct{}{}
	}
	for _, name := range virtualizationDashboardNames {
		assert.NotContains(t, names, name)
	}
}

func TestReconcileCOOOperatorCatalogSource(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = persesv1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	_ = operatorsv1.AddToScheme(scheme)
	_ = operatorsv1alpha1.AddToScheme(scheme)

	tests := []struct {
		name         string
		opts         addon.Options
		wantSource   string
		wantSourceNS string
	}{
		{
			name:         "defaults to the redhat-operators catalog",
			opts:         addon.Options{},
			wantSource:   addoncfg.DefaultCooCatalogSource,
			wantSourceNS: addoncfg.DefaultCooCatalogSourceNamespace,
		},
		{
			name: "uses the custom catalog from the addon options",
			opts: addon.Options{
				COO: addon.COOOptions{
					CatalogSource:          "cs-redhat-operator-index-v4-20",
					CatalogSourceNamespace: "mirrored-catalogs",
				},
			},
			wantSource:   "cs-redhat-operator-index-v4-20",
			wantSourceNS: "mirrored-catalogs",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
			r := &HubResourceReconciler{
				Client: fakeClient,
				Logger: logr.Discard(),
				Opts:   tt.opts,
			}

			require.NoError(t, r.reconcileCOOOperator(t.Context(), true))

			sub := &operatorsv1alpha1.Subscription{}
			require.NoError(t, fakeClient.Get(t.Context(),
				client.ObjectKey{Namespace: addoncfg.CooSubscriptionNamespace, Name: addoncfg.CooSubscriptionName}, sub))
			require.NotNil(t, sub.Spec)
			assert.Equal(t, tt.wantSource, sub.Spec.CatalogSource)
			assert.Equal(t, tt.wantSourceNS, sub.Spec.CatalogSourceNamespace)
		})
	}
}
