package resource

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	"github.com/go-logr/logr"
	operatorsv1 "github.com/operator-framework/api/pkg/operators/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	persesv1 "github.com/perses/perses-operator/api/v1alpha1"
	uiplugin "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/mcoagateway"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func newTestScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = certmanagerv1.AddToScheme(scheme)
	_ = apiextensionsv1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	_ = persesv1.AddToScheme(scheme)
	_ = uiplugin.AddToScheme(scheme)
	return scheme
}

func TestLokiDatasourceClientCertificateLifecycle(t *testing.T) {
	k8s := fake.NewClientBuilder().WithScheme(newTestScheme()).
		WithObjects(&apiextensionsv1.CustomResourceDefinition{Name: persesDatasourceCRDName}).Build()
	r := &HubResourceReconciler{Client: k8s, Logger: logr.Discard()}
	ctx := t.Context()

	require.NoError(t, r.reconcileDatasources(ctx, false, false, true))

	cert := &certmanagerv1.Certificate{}
	certKey := client.ObjectKey{Name: mcoagateway.DefaultPersesLokiClientMTLSSecretName, Namespace: addoncfg.InstallNamespace}
	require.NoError(t, k8s.Get(ctx, certKey, cert))
	assert.Equal(t, ManagedByLabelValue, cert.Labels[addoncfg.ManagedByK8sLabelKey])
	require.NotNil(t, cert.Spec.SecretTemplate)
	assert.Equal(t, ManagedByLabelValue, cert.Spec.SecretTemplate.Labels[addoncfg.ManagedByK8sLabelKey])
	assert.Contains(t, cert.Spec.Usages, certmanagerv1.UsageClientAuth)

	ds := &persesv1.PersesDatasource{}
	dsKey := client.ObjectKey{Name: dsLoki, Namespace: addoncfg.InstallNamespace}
	require.NoError(t, k8s.Get(ctx, dsKey, ds))
	require.NotNil(t, ds.Spec.Client)
	require.NotNil(t, ds.Spec.Client.TLS)
	require.NotNil(t, ds.Spec.Client.TLS.CaCert)
	require.NotNil(t, ds.Spec.Client.TLS.UserCert)
	assert.Equal(t, mcoagateway.DefaultStorageMTLSSecretName, ds.Spec.Client.TLS.CaCert.Name)
	assert.Equal(t, "ca.crt", ds.Spec.Client.TLS.CaCert.CertPath)
	assert.Equal(t, cert.Spec.SecretName, ds.Spec.Client.TLS.UserCert.Name)
	assert.Equal(t, "tls.crt", ds.Spec.Client.TLS.UserCert.CertPath)
	assert.Equal(t, "tls.key", ds.Spec.Client.TLS.UserCert.PrivateKeyPath)

	issuedSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: cert.Spec.SecretName, Namespace: addoncfg.InstallNamespace,
		Labels: cert.Spec.SecretTemplate.Labels,
	}}
	require.NoError(t, k8s.Create(ctx, issuedSecret))

	require.NoError(t, r.reconcileDatasources(ctx, false, false, false))
	assert.True(t, errors.IsNotFound(k8s.Get(ctx, dsKey, ds)))
	assert.True(t, errors.IsNotFound(k8s.Get(ctx, certKey, cert)))
	assert.True(t, errors.IsNotFound(k8s.Get(ctx, certKey, issuedSecret)))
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
	assert.Contains(t, names, "acm-logs")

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
// builder combined is expected to produce, plus any retiredDashboardNames
// kept around so cleanupOrphanDashboards can still recognize and delete them.
// Update it only when a dashboard is intentionally added, renamed, or removed.
var allDashboardNames = []string{
	"acm-alert-analysis",
	"acm-alerts-by-cluster",
	"acm-cluster-rsrc-use",
	"acm-clusters-by-alert",
	"acm-clusters-overview",
	"acm-hcp-overview",
	"acm-hcp-resources",
	"acm-incidents-overview",
	"acm-logs",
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
	"acm-thanos-bucket",
	"acm-virtual-machines-by-time-in-status",
	"acm-virtual-machines-inventory",
	"acm-virtual-machines-service-level",
	"acm-virtual-machines-top-consumers",
	"acm-virtual-machines-utilization",
	"api-server-overview", // retired, kept for upgrade cleanup; see retiredDashboardNames
	"etcd-overview",       // retired, kept for upgrade cleanup; see retiredDashboardNames
	"k8s-apiserver",
	"k8s-compute-resources-cluster",
	"k8s-compute-resources-namespace-pods",
	"k8s-compute-resources-namespace-workloads",
	"k8s-compute-resources-node-pods",
	"k8s-compute-resources-pod",
	"k8s-compute-resources-workload",
	"k8s-etcd",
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

// Dashboard names produced by buildK8sPersesDashboards: the community-mixins
// Kubernetes mixins (which emit v1alpha2 PersesDashboards that
// runtimeObjectsToDashboardCRs converts to the v1alpha1 CRs applied on the
// hub), plus the custom API server and etcd dashboards built from
// dashboard.Builder.
var k8sMixinDashboardNames = []string{
	"k8s-apiserver",
	"k8s-etcd",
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

func TestBuildLokiPersesDashboards(t *testing.T) {
	dashboards, err := buildLokiPersesDashboards()
	require.NoError(t, err)
	require.Len(t, dashboards, 1)

	db := dashboards[0]
	assert.Equal(t, "acm-logs", db.Name)
	assert.Equal(t, addoncfg.InstallNamespace, db.Namespace)
	assert.Equal(t, ManagedByLabelValue, db.Labels[addoncfg.ManagedByK8sLabelKey])
	require.Len(t, db.Spec.Panels, 1)
	panel := db.Spec.Panels["0_0"]
	require.NotNil(t, panel)
	assert.Equal(t, "LogsTable", panel.Spec.Plugin.Kind)
	require.Len(t, panel.Spec.Queries, 1)
	query := panel.Spec.Queries[0]
	assert.Equal(t, "LogQuery", query.Kind)
	assert.Equal(t, "LokiLogQuery", query.Spec.Plugin.Kind)

	querySpec, err := json.Marshal(query.Spec.Plugin.Spec)
	require.NoError(t, err)
	assert.JSONEq(t, `{"query":"{k8s_namespace_name=~\".+\"}","datasource":{"kind":"LokiDatasource","name":"loki-datasource"}}`, string(querySpec))
}

func TestBuildDesiredDashboardsIncludesLokiOnlyWithDefaultStack(t *testing.T) {
	reconciler := &HubResourceReconciler{
		Logger: logr.Discard(),
		Opts: addon.Options{Platform: addon.PlatformOptions{
			Logs: addon.LogsOptions{DefaultStack: true},
		}},
	}

	dashboards := reconciler.buildDesiredDashboards(false, false)
	require.Len(t, dashboards, 1)
	assert.Equal(t, "acm-logs", dashboards[0].Name)

	reconciler.Opts.Platform.Logs.DefaultStack = false
	assert.Empty(t, reconciler.buildDesiredDashboards(false, false))
}

func TestReconcileUIPluginForPersesDashboards(t *testing.T) {
	tests := []struct {
		name    string
		opts    addon.PlatformOptions
		wantACM bool
	}{
		{
			name: "logs only",
			opts: addon.PlatformOptions{Logs: addon.LogsOptions{DefaultStack: true}},
		},
		{
			name: "right-sizing with metrics UI disabled",
			opts: addon.PlatformOptions{
				AnalyticsOptions: addon.AnalyticsOptions{
					RightSizing: addon.RightSizingOptions{Delegated: true, NamespaceEnabled: true},
				},
			},
			wantACM: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k8s := fake.NewClientBuilder().WithScheme(addoncfg.NewScheme()).WithObjects(
				&apiextensionsv1.CustomResourceDefinition{
					Name: persesDashboardCRDName,
					Spec: apiextensionsv1.CustomResourceDefinitionSpec{
						Versions: []apiextensionsv1.CustomResourceDefinitionVersion{
							{Name: persesv1.GroupVersion.Version, Served: true, Storage: true},
						},
					},
				},
				&apiextensionsv1.CustomResourceDefinition{Name: persesDatasourceCRDName},
			).Build()
			r := &HubResourceReconciler{
				Client: k8s,
				Logger: logr.Discard(),
				Opts:   addon.Options{Platform: tt.opts},
			}

			require.NoError(t, r.Reconcile(t.Context(), false, false))

			plugin := &uiplugin.UIPlugin{}
			require.NoError(t, k8s.Get(t.Context(), client.ObjectKey{Name: uiPluginName}, plugin))
			monitoring := plugin.Spec.Monitoring
			require.NotNil(t, monitoring)
			require.NotNil(t, monitoring.Perses)
			assert.True(t, monitoring.Perses.Enabled)
			if !tt.wantACM {
				assert.Nil(t, monitoring.ACM)
				return
			}

			require.NotNil(t, monitoring.ACM)
			assert.True(t, monitoring.ACM.Enabled)
			assert.NotEmpty(t, monitoring.ACM.ThanosQuerier.Url)
			assert.NotEmpty(t, monitoring.ACM.Alertmanager.Url)
		})
	}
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

func TestBuildDesiredDashboardsMetricsInspectorGating(t *testing.T) {
	inspectorDashboards := []string{
		"acm-metrics-cardinality-overview",
		"acm-metrics-cardinality-cluster",
		"acm-metrics-cardinality-name",
		"acm-thanos-bucket",
	}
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

	for _, deployed := range []bool{true, false} {
		names := map[string]struct{}{}
		for _, db := range reconciler.buildDesiredDashboards(deployed, false) {
			names[db.Name] = struct{}{}
		}
		for _, name := range inspectorDashboards {
			if deployed {
				assert.Contains(t, names, name, "metrics inspector deployed")
			} else {
				assert.NotContains(t, names, name, "metrics inspector not deployed")
			}
		}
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

func TestGetPersesCRD(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, apiextensionsv1.AddToScheme(scheme))

	tests := []struct {
		name     string
		present  bool  // the API reader holds the CRD
		deleting bool  // the CRD has a deletion timestamp
		readErr  error // the API reader returns this error instead of the CRD
		wait     bool  // the caller retries after a delay
	}{
		{name: "CRD present", present: true},
		{name: "CRD missing", wait: true},
		{name: "CRD read forbidden", readErr: errors.NewForbidden(apiextensionsv1.Resource("customresourcedefinitions"), "perses", assert.AnError)},
		{name: "CRD being deleted", present: true, deleting: true, wait: true},
	}
	for _, tt := range tests {
		for _, crdName := range []string{persesDashboardCRDName, persesDatasourceCRDName} {
			t.Run(tt.name+"/"+crdName, func(t *testing.T) {
				apiReader := fake.NewClientBuilder().WithScheme(scheme)
				if tt.present {
					crd := &apiextensionsv1.CustomResourceDefinition{Name: crdName}
					if tt.deleting {
						crd.DeletionTimestamp = &metav1.Time{Time: time.Now()}
						crd.Finalizers = []string{"test.perses.dev/keep"}
					}
					apiReader = apiReader.WithObjects(crd)
				}
				if tt.readErr != nil {
					apiReader = apiReader.WithInterceptorFuncs(interceptor.Funcs{
						Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
							return tt.readErr
						},
					})
				}
				r := &HubResourceReconciler{
					// The CRD is only in the API reader: the read must not use the cache.
					Client:    fake.NewClientBuilder().WithScheme(scheme).Build(),
					APIReader: apiReader.Build(),
					Logger:    logr.Discard(),
				}

				crd, err := r.getPersesCRD(t.Context(), crdName)
				switch {
				case tt.wait:
					require.ErrorIs(t, err, ErrPersesAPINotReady)
					require.ErrorContains(t, err, crdName)
					assert.Nil(t, crd)
				case tt.readErr != nil:
					// A read error other than NotFound is a reconcile error, not a wait.
					require.ErrorIs(t, err, tt.readErr)
					require.NotErrorIs(t, err, ErrPersesAPINotReady)
					assert.Nil(t, crd)
				default:
					require.NoError(t, err)
					require.NotNil(t, crd)
					assert.Equal(t, crdName, crd.Name)
				}
			})
		}
	}
}

func TestCheckDashboardWriteReadiness(t *testing.T) {
	dashboardCRD := func(conversion *apiextensionsv1.CustomResourceConversion, versions ...apiextensionsv1.CustomResourceDefinitionVersion) *apiextensionsv1.CustomResourceDefinition {
		return &apiextensionsv1.CustomResourceDefinition{
			Name: persesDashboardCRDName,
			Spec: apiextensionsv1.CustomResourceDefinitionSpec{
				Versions:   versions,
				Conversion: conversion,
			},
		}
	}
	v1alpha1 := apiextensionsv1.CustomResourceDefinitionVersion{Name: "v1alpha1", Served: true}
	v1alpha1Storage := apiextensionsv1.CustomResourceDefinitionVersion{Name: "v1alpha1", Served: true, Storage: true}
	v1alpha1Unserved := apiextensionsv1.CustomResourceDefinitionVersion{Name: "v1alpha1"}
	v1alpha2Storage := apiextensionsv1.CustomResourceDefinitionVersion{Name: "v1alpha2", Served: true, Storage: true}
	webhook := &apiextensionsv1.CustomResourceConversion{Strategy: apiextensionsv1.WebhookConverter}
	none := &apiextensionsv1.CustomResourceConversion{Strategy: apiextensionsv1.NoneConverter}

	tests := []struct {
		name  string
		crd   *apiextensionsv1.CustomResourceDefinition
		ready bool // dashboard writes may start
		wait  bool // the caller retries after a delay
	}{
		{name: "v1alpha1 not served", crd: dashboardCRD(webhook, v1alpha1Unserved, v1alpha2Storage)},
		{name: "v1alpha1 removed", crd: dashboardCRD(webhook, v1alpha2Storage)},
		{name: "v1alpha1 is the storage version", crd: dashboardCRD(nil, v1alpha1Storage), ready: true},
		{name: "v1alpha2 storage without conversion", crd: dashboardCRD(nil, v1alpha1, v1alpha2Storage), wait: true},
		{name: "v1alpha2 storage with None conversion", crd: dashboardCRD(none, v1alpha1, v1alpha2Storage), wait: true},
		{name: "v1alpha2 storage with webhook conversion", crd: dashboardCRD(webhook, v1alpha1, v1alpha2Storage), ready: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkDashboardWriteReadiness(tt.crd)
			switch {
			case tt.ready:
				require.NoError(t, err)
			case tt.wait:
				require.ErrorIs(t, err, ErrPersesAPINotReady)
				require.ErrorContains(t, err, persesDashboardCRDName)
			default:
				require.ErrorIs(t, err, errPersesWriteVersionNotServed)
				require.NotErrorIs(t, err, ErrPersesAPINotReady)
			}
		})
	}
}
