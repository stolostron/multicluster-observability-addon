package defaulthubstack

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	operatorsv1 "github.com/operator-framework/api/pkg/operators/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	persesv1 "github.com/perses/perses-operator/api/v1alpha1"
	uiplugin "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	cooresource "github.com/stolostron/multicluster-observability-addon/internal/coo/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func allGVKsRegistered() map[schema.GroupVersionKind]bool {
	return map[schema.GroupVersionKind]bool{
		{Group: "perses.dev", Version: "v1alpha1", Kind: "PersesDashboard"}:          true,
		{Group: "perses.dev", Version: "v1alpha1", Kind: "PersesDatasource"}:         true,
		{Group: "observability.openshift.io", Version: "v1alpha1", Kind: "UIPlugin"}: true,
	}
}

func newTestScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = apiextensionsv1.AddToScheme(scheme)
	_ = certmanagerv1.AddToScheme(scheme)
	_ = addonv1beta1.Install(scheme)
	_ = operatorsv1.AddToScheme(scheme)
	_ = operatorsv1alpha1.AddToScheme(scheme)
	_ = persesv1.AddToScheme(scheme)
	_ = uiplugin.AddToScheme(scheme)
	return scheme
}

func persesDashboardCRD() *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		Name: "persesdashboards.perses.dev",
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: persesv1.GroupVersion.Version, Served: true, Storage: true},
			},
		},
	}
}

// persesDatasourceCRD returns the datasource CRD. The hub reconciler reads it
// before it writes datasources.
func persesDatasourceCRD() *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		Name: "persesdatasources.perses.dev",
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: persesv1.GroupVersion.Version, Served: true, Storage: true},
			},
		},
	}
}

// persesDashboardCRDWithoutWebhook returns the dashboard CRD as OLM leaves it after
// the COO CSV is removed: v1alpha2 is the storage version and conversion is None.
func persesDashboardCRDWithoutWebhook() *apiextensionsv1.CustomResourceDefinition {
	crd := persesDashboardCRD()
	crd.Spec.Versions[0].Storage = false
	crd.Spec.Versions = append(crd.Spec.Versions,
		apiextensionsv1.CustomResourceDefinitionVersion{Name: "v1alpha2", Served: true, Storage: true})
	crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{Strategy: apiextensionsv1.NoneConverter}
	return crd
}

// countLogs counts the log lines with message msg.
func countLogs(logs []string, msg string) int {
	n := 0
	for _, line := range logs {
		if strings.Contains(line, `"msg"="`+msg+`"`) {
			n++
		}
	}
	return n
}

func TestManagedByPredicate(t *testing.T) {
	managedObj := &corev1.ConfigMap{
		Labels: map[string]string{
			addoncfg.ManagedByK8sLabelKey: cooresource.ManagedByLabelValue,
		},
	}
	unmanagedObj := &corev1.ConfigMap{}

	t.Run("ignores create events", func(t *testing.T) {
		assert.False(t, managedByPredicate.Create(event.CreateEvent{Object: managedObj}))
	})

	t.Run("ignores update events", func(t *testing.T) {
		assert.False(t, managedByPredicate.Update(event.UpdateEvent{ObjectNew: managedObj}))
	})

	t.Run("delete triggers for managed resource", func(t *testing.T) {
		assert.True(t, managedByPredicate.Delete(event.DeleteEvent{Object: managedObj}))
	})

	t.Run("delete ignores unmanaged resource", func(t *testing.T) {
		assert.False(t, managedByPredicate.Delete(event.DeleteEvent{Object: unmanagedObj}))
	})
}

func TestMCOAAODCPredicate(t *testing.T) {
	t.Run("matches MCOA AODC", func(t *testing.T) {
		obj := &addonv1beta1.AddOnDeploymentConfig{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		}
		assert.True(t, mcoaAODCPredicate.Create(event.CreateEvent{Object: obj}))
	})

	t.Run("rejects wrong name", func(t *testing.T) {
		obj := &addonv1beta1.AddOnDeploymentConfig{
			Name:      "wrong-name",
			Namespace: addoncfg.InstallNamespace,
		}
		assert.False(t, mcoaAODCPredicate.Create(event.CreateEvent{Object: obj}))
	})

	t.Run("rejects wrong namespace", func(t *testing.T) {
		obj := &addonv1beta1.AddOnDeploymentConfig{
			Name:      addoncfg.Name,
			Namespace: "wrong-ns",
		}
		assert.False(t, mcoaAODCPredicate.Create(event.CreateEvent{Object: obj}))
	})

	t.Run("ignores update when generation is unchanged", func(t *testing.T) {
		oldObj := &addonv1beta1.AddOnDeploymentConfig{
			Name:       addoncfg.Name,
			Namespace:  addoncfg.InstallNamespace,
			Generation: 1,
		}
		newObj := &addonv1beta1.AddOnDeploymentConfig{
			Name:       addoncfg.Name,
			Namespace:  addoncfg.InstallNamespace,
			Generation: 1,
		}
		assert.False(t, mcoaAODCPredicate.Update(event.UpdateEvent{ObjectOld: oldObj, ObjectNew: newObj}))
	})

	t.Run("triggers update when generation changed", func(t *testing.T) {
		oldObj := &addonv1beta1.AddOnDeploymentConfig{
			Name:       addoncfg.Name,
			Namespace:  addoncfg.InstallNamespace,
			Generation: 1,
		}
		newObj := &addonv1beta1.AddOnDeploymentConfig{
			Name:       addoncfg.Name,
			Namespace:  addoncfg.InstallNamespace,
			Generation: 2,
		}
		assert.True(t, mcoaAODCPredicate.Update(event.UpdateEvent{ObjectOld: oldObj, ObjectNew: newObj}))
	})
}

func TestReconcile_AODCNotFound(t *testing.T) {
	scheme := newTestScheme()
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &DefaultHubStackReconciler{
		Client: fakeClient,
		Log:    logr.Discard(),
		Scheme: scheme,
	}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)
}

func TestReconcile_DynamicWatchesPendingRequeues(t *testing.T) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(aodc, persesDashboardCRD(), persesDatasourceCRD()).Build()

	r := &DefaultHubStackReconciler{
		Client: fakeClient,
		Log:    logr.Discard(),
		Scheme: scheme,
		// watchedGVKs is empty and mapper is nil -> registration incomplete for required Perses resources
	}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, result.RequeueAfter)
}

func TestReconcile_EmptyOptions(t *testing.T) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(aodc).Build()

	r := &DefaultHubStackReconciler{
		Client: fakeClient,
		Log:    logr.Discard(),
		Scheme: scheme,
		// watchedGVKs is intentionally empty to ensure disabled features do not cause 30s requeue
	}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)

	uip := &uiplugin.UIPlugin{}
	err = fakeClient.Get(t.Context(), client.ObjectKey{Name: "monitoring"}, uip)
	assert.Error(t, err, "UIPlugin should not exist with empty options")
}

func TestReconcile_COOSubscriptionWrongChannel(t *testing.T) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyPlatformMetricsCollection, Value: string(addon.PrometheusAgentV1alpha1)},
				{Name: addon.KeyMetricsHubHostname, Value: "https://the-hub.com"},
			},
		},
	}
	sub := &operatorsv1alpha1.Subscription{
		Name:      addoncfg.CooSubscriptionName,
		Namespace: addoncfg.CooSubscriptionNamespace,
		Spec: &operatorsv1alpha1.SubscriptionSpec{
			Channel: "wrong-channel",
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(aodc, sub).Build()

	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         logr.Discard(),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.ErrorIs(t, err, addoncfg.ErrInvalidSubscriptionChannel)
}

func TestReconcile_RightSizingInstallsCOOOnHub(t *testing.T) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
			},
		},
	}
	dashboardCRD := persesDashboardCRDWithoutWebhook()
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(aodc, dashboardCRD, persesDatasourceCRD()).Build()

	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         logr.Discard(),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	require.Positive(t, result.RequeueAfter)

	// The UIPlugin enables Perses even while dashboards wait for the conversion webhook.
	uip := &uiplugin.UIPlugin{}
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKey{Name: "monitoring"}, uip))
	require.NotNil(t, uip.Spec.Monitoring)
	require.NotNil(t, uip.Spec.Monitoring.Perses)
	assert.True(t, uip.Spec.Monitoring.Perses.Enabled)

	dashboard := &persesv1.PersesDashboard{}
	err = fakeClient.Get(t.Context(), client.ObjectKey{Name: "acm-rs-namespace-overview", Namespace: addoncfg.AnalyticsNamespace}, dashboard)
	require.True(t, errors.IsNotFound(err), "dashboard must wait for conversion: %v", err)

	// The dashboard wait does not hold back the datasource.
	require.NoError(t, fakeClient.Get(t.Context(), types.NamespacedName{
		Name:      "rbac-query-proxy-datasource",
		Namespace: addoncfg.AnalyticsNamespace,
	}, &persesv1.PersesDatasource{}), "the analytics datasource must not wait for the dashboard conversion")

	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(dashboardCRD), dashboardCRD))
	dashboardCRD.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
		Strategy: apiextensionsv1.WebhookConverter,
		Webhook: &apiextensionsv1.WebhookConversion{
			ClientConfig: &apiextensionsv1.WebhookClientConfig{
				Service: &apiextensionsv1.ServiceReference{Name: "perses-operator-service", Namespace: addoncfg.CooSubscriptionNamespace},
			},
			ConversionReviewVersions: []string{"v1"},
		},
	}
	require.NoError(t, fakeClient.Update(t.Context(), dashboardCRD))
	result, err = r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKey{Name: "acm-rs-namespace-overview", Namespace: addoncfg.AnalyticsNamespace}, dashboard))

	// COO Subscription should be created on hub for right-sizing dashboards
	sub := &operatorsv1alpha1.Subscription{}
	err = fakeClient.Get(t.Context(), types.NamespacedName{
		Name:      addoncfg.CooSubscriptionName,
		Namespace: addoncfg.CooSubscriptionNamespace,
	}, sub)
	require.NoError(t, err, "COO Subscription should exist when right-sizing is enabled on hub")
	assert.Equal(t, addoncfg.CooSubscriptionChannel, sub.Spec.Channel)
	assert.Equal(t, cooresource.ManagedByLabelValue, sub.Labels[addoncfg.ManagedByK8sLabelKey])

	// OperatorGroup should also be created
	og := &operatorsv1.OperatorGroup{}
	err = fakeClient.Get(t.Context(), types.NamespacedName{
		Name:      addoncfg.CooSubscriptionNamespace,
		Namespace: addoncfg.CooSubscriptionNamespace,
	}, og)
	require.NoError(t, err, "COO OperatorGroup should exist when right-sizing is enabled on hub")

	// Analytics namespace should be created for right-sizing dashboards
	ns := &corev1.Namespace{}
	err = fakeClient.Get(t.Context(), types.NamespacedName{Name: addoncfg.AnalyticsNamespace}, ns)
	require.NoError(t, err, "analytics namespace should exist when right-sizing is enabled")

	// Datasource should be created in analytics namespace
	ds := &persesv1.PersesDatasource{}
	err = fakeClient.Get(t.Context(), types.NamespacedName{
		Name:      "rbac-query-proxy-datasource",
		Namespace: addoncfg.AnalyticsNamespace,
	}, ds)
	require.NoError(t, err, "analytics datasource should exist when right-sizing is enabled")
}

// TestReconcile_PrunedDashboardApplyWaitsForPersesAPI covers each way an apply
// response can lose dashboard content. Some dashboards have no variables, so lost
// panels alone must also count.
func TestReconcile_PrunedDashboardApplyWaitsForPersesAPI(t *testing.T) {
	tests := []struct {
		name   string
		fields []string
	}{
		{name: "variables and panels lost", fields: []string{"variables", "panels"}},
		{name: "variables lost", fields: []string{"variables"}},
		{name: "panels lost", fields: []string{"panels"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testPrunedDashboardApply(t, tt.fields)
		})
	}
}

// testPrunedDashboardApply reconciles while each dashboard apply response comes back
// without the given spec fields, then once the API server keeps the full dashboard.
func testPrunedDashboardApply(t *testing.T, fields []string) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			// Namespace right-sizing builds a single dashboard. Virtualization adds more,
			// so the test can tell whether a reconcile stops at the first pruned one.
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
				{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "enabled"},
			},
		},
	}
	prune := true
	pruned := 0
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(aodc, persesDashboardCRD(), persesDatasourceCRD()).
		WithInterceptorFuncs(interceptor.Funcs{
			// The fake client cannot prune. Answer like an API server that has yet to
			// observe the CRD update: the dashboard comes back without those fields.
			Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
				u, ok := obj.(interface {
					GetKind() string
					UnstructuredContent() map[string]any
				})
				if !prune || !ok || u.GetKind() != "PersesDashboard" {
					return c.Apply(ctx, obj, opts...)
				}
				for _, field := range fields {
					unstructured.RemoveNestedField(u.UnstructuredContent(), "spec", field)
				}
				pruned++
				return nil
			},
		}).Build()

	var logs []string
	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         funcr.New(func(_, args string) { logs = append(logs, args) }, funcr.Options{}),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	for range 2 {
		result, err := r.Reconcile(t.Context(), reconcile.Request{})
		require.NoError(t, err)
		assert.Equal(t, 10*time.Second, result.RequeueAfter)
	}
	assert.Equal(t, 2, pruned, "each reconcile must stop at the first pruned dashboard")
	assert.Equal(t, 1, countLogs(logs, "waiting for Perses API"), "only the first wait logs at the default verbosity")

	prune = false
	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)
	assert.Equal(t, 1, countLogs(logs, "finished waiting for Perses API"))

	dashboard := &persesv1.PersesDashboard{}
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKey{Name: "acm-rs-namespace-overview", Namespace: addoncfg.AnalyticsNamespace}, dashboard))
	assert.NotEmpty(t, dashboard.Spec.Variables)
	assert.NotEmpty(t, dashboard.Spec.Panels)
}

func managedLabels() map[string]string {
	return map[string]string{addoncfg.ManagedByK8sLabelKey: cooresource.ManagedByLabelValue}
}

func hubStackAODC(vars ...addonv1beta1.CustomizedVariable) *addonv1beta1.AddOnDeploymentConfig {
	return &addonv1beta1.AddOnDeploymentConfig{
		Name: addoncfg.Name, Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{CustomizedVariables: vars},
	}
}

func managedDashboard(namespace, name string) *persesv1.PersesDashboard {
	return &persesv1.PersesDashboard{Name: name, Namespace: namespace, Labels: managedLabels()}
}

func managedDatasource(namespace, name string) *persesv1.PersesDatasource {
	ds := &persesv1.PersesDatasource{Name: name, Namespace: namespace, Labels: managedLabels()}
	// The Perses model rejects a datasource without a plugin kind when the fake client reads it.
	ds.Spec.Config.Plugin.Kind = "PrometheusDatasource"
	return ds
}

// applyKind returns the kind of a server-side apply configuration.
func applyKind(obj runtime.ApplyConfiguration) string {
	if u, ok := obj.(interface{ GetKind() string }); ok {
		return u.GetKind()
	}
	return ""
}

// persesNoKindMatch is the error a client returns for a Perses kind whose API is missing.
func persesNoKindMatch(kind string) error {
	return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "perses.dev", Kind: kind}, SearchedVersions: []string{"v1alpha1"}}
}

// exists reports whether obj exists on the hub, and reads it into obj when it does.
func exists(t testing.TB, c client.Client, obj client.Object) bool {
	t.Helper()
	err := c.Get(t.Context(), client.ObjectKeyFromObject(obj), obj)
	if errors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

// TestReconcile_PersesWaitStillReconcilesOtherResources checks that a wait for the
// Perses API defers only the writes that have to wait. The rest of the pass still
// runs: the orphan dashboard cleanup, the datasources, the UIPlugin, the analytics
// namespace and the COO teardown. Any other error still stops the pass at once.
func TestReconcile_PersesWaitStillReconcilesOtherResources(t *testing.T) {
	rsNamespaceOffVMOn := []addonv1beta1.CustomizedVariable{
		{Name: addon.KeyRightSizingDelegated, Value: "true"},
		{Name: addon.KeyPlatformNamespaceRightSizing, Value: "disabled"},
		{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "enabled"},
	}
	rsNamespaceOn := []addonv1beta1.CustomizedVariable{
		{Name: addon.KeyRightSizingDelegated, Value: "true"},
		{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
	}
	metricsUIOnly := []addonv1beta1.CustomizedVariable{
		{Name: addon.KeyPlatformMetricsCollection, Value: string(addon.PrometheusAgentV1alpha1)},
		{Name: addon.KeyPlatformMetricsUI, Value: string(addon.UIPluginV1alpha1)},
		{Name: addon.KeyMetricsHubHostname, Value: "https://thanos-querier.example.com"},
	}
	deletingDashboardCRD := persesDashboardCRD()
	deletingDashboardCRD.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	deletingDashboardCRD.Finalizers = []string{"test.perses.dev/keep"}
	unservedDashboardCRD := persesDashboardCRDWithoutWebhook()
	unservedDashboardCRD.Spec.Versions[0].Served = false
	uiPlugin := func() *uiplugin.UIPlugin {
		return &uiplugin.UIPlugin{Name: "monitoring"}
	}

	const conversionWait = "perses API not ready: waiting for persesdashboards.perses.dev to configure webhook conversion for v1alpha1 writes"

	tests := []struct {
		name    string
		vars    []addonv1beta1.CustomizedVariable
		objs    []client.Object // CRDs and resources on the hub before the pass
		noMatch []string        // kinds whose API is missing
		// datasourceErr is returned by every datasource apply, dashboardErr by
		// every dashboard apply, and deleteErr by every dashboard delete.
		datasourceErr error
		dashboardErr  error
		deleteErr     error
		// wantErr is part of the reconcile error the pass must return. When it is
		// empty, the pass must wait with wantReason.
		wantErr         string
		wantReason      string
		wantDashboards  bool            // the pass applies dashboards
		noDashboardList bool            // the pass must not list dashboards
		absent          []client.Object // must not exist after the pass
		kept            []client.Object // must exist after the pass, unchanged
		present         []client.Object // must exist after the pass
	}{
		{
			name: "part of right-sizing turned off",
			vars: rsNamespaceOffVMOn,
			objs: []client.Object{
				persesDashboardCRDWithoutWebhook(), persesDatasourceCRD(),
				managedDashboard(addoncfg.AnalyticsNamespace, "acm-rs-namespace-overview"),
				managedDashboard(addoncfg.AnalyticsNamespace, "acm-rightsizing-openshift-virtualization"),
				managedDashboard(addoncfg.AnalyticsNamespace, "user-custom-dashboard"),
			},
			wantReason: conversionWait,
			absent: []client.Object{
				// The orphan is deleted.
				managedDashboard(addoncfg.AnalyticsNamespace, "acm-rs-namespace-overview"),
			},
			kept: []client.Object{
				managedDashboard(addoncfg.AnalyticsNamespace, "acm-rightsizing-openshift-virtualization"),
				managedDashboard(addoncfg.AnalyticsNamespace, "user-custom-dashboard"),
			},
			present: []client.Object{managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource")},
		},
		{
			name: "metrics UI off: install namespace datasources deleted",
			vars: rsNamespaceOn,
			objs: []client.Object{
				persesDashboardCRDWithoutWebhook(), persesDatasourceCRD(),
				managedDatasource(addoncfg.InstallNamespace, "rbac-query-proxy-datasource"),
				managedDatasource(addoncfg.InstallNamespace, "platform-prometheus-datasource"),
			},
			wantReason: conversionWait,
			absent: []client.Object{
				managedDatasource(addoncfg.InstallNamespace, "rbac-query-proxy-datasource"),
				managedDatasource(addoncfg.InstallNamespace, "platform-prometheus-datasource"),
			},
			present: []client.Object{managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource")},
		},
		{
			name: "right-sizing off: analytics namespace and datasource deleted",
			vars: metricsUIOnly,
			objs: []client.Object{
				persesDashboardCRDWithoutWebhook(), persesDatasourceCRD(),
				&corev1.Namespace{Name: addoncfg.AnalyticsNamespace, Labels: managedLabels()},
				managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource"),
			},
			wantReason: conversionWait,
			absent: []client.Object{
				&corev1.Namespace{Name: addoncfg.AnalyticsNamespace},
				managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource"),
			},
			present: []client.Object{
				managedDatasource(addoncfg.InstallNamespace, "rbac-query-proxy-datasource"),
				managedDatasource(addoncfg.InstallNamespace, "platform-prometheus-datasource"),
			},
		},
		{
			name: "COO installed by someone else: MCOA's COO resources torn down",
			vars: rsNamespaceOn,
			objs: []client.Object{
				persesDashboardCRDWithoutWebhook(), persesDatasourceCRD(),
				&operatorsv1alpha1.Subscription{
					Name: addoncfg.CooSubscriptionName, Namespace: "openshift-operators",
					Spec: &operatorsv1alpha1.SubscriptionSpec{Channel: addoncfg.CooSubscriptionChannel, Package: addoncfg.CooSubscriptionName},
				},
				&operatorsv1.OperatorGroup{Name: addoncfg.CooSubscriptionNamespace, Namespace: addoncfg.CooSubscriptionNamespace, Labels: managedLabels()},
				&corev1.Namespace{Name: addoncfg.CooSubscriptionNamespace, Labels: managedLabels()},
			},
			wantReason: conversionWait,
			absent: []client.Object{
				&operatorsv1.OperatorGroup{Name: addoncfg.CooSubscriptionNamespace, Namespace: addoncfg.CooSubscriptionNamespace},
				&corev1.Namespace{Name: addoncfg.CooSubscriptionNamespace},
			},
		},
		{
			name:       "dashboard and datasource APIs missing",
			vars:       rsNamespaceOn,
			noMatch:    []string{"PersesDashboard", "PersesDatasource"},
			wantReason: "perses API not ready: waiting for persesdashboards.perses.dev",
			// A cached List of a kind whose CRD is gone can block.
			noDashboardList: true,
			present:         []client.Object{uiPlugin()},
		},
		{
			name:           "datasource API missing",
			vars:           rsNamespaceOn,
			objs:           []client.Object{persesDashboardCRD()},
			noMatch:        []string{"PersesDatasource"},
			wantReason:     "perses API not ready: waiting for persesdatasources.perses.dev",
			wantDashboards: true,
			present:        []client.Object{uiPlugin()},
		},
		{
			name: "dashboard CRD being deleted",
			vars: rsNamespaceOn,
			objs: []client.Object{
				deletingDashboardCRD, persesDatasourceCRD(),
				managedDashboard(addoncfg.AnalyticsNamespace, "acm-rs-pod-overview"),
			},
			wantReason: "perses API not ready: persesdashboards.perses.dev is being deleted",
			// The API server deletes the dashboards with their CRD, so the pass
			// does not list them.
			noDashboardList: true,
			kept:            []client.Object{managedDashboard(addoncfg.AnalyticsNamespace, "acm-rs-pod-overview")},
			present:         []client.Object{managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource")},
		},
		{
			name:    "v1alpha1 not served",
			vars:    rsNamespaceOn,
			objs:    []client.Object{unservedDashboardCRD, persesDatasourceCRD()},
			wantErr: "write version is not served",
			absent:  []client.Object{managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource")},
		},
		{
			// A real error is never hidden behind the dashboard wait.
			name:          "datasource write fails while dashboards wait",
			vars:          rsNamespaceOn,
			objs:          []client.Object{persesDashboardCRDWithoutWebhook(), persesDatasourceCRD()},
			datasourceErr: errors.NewServiceUnavailable("datasource write refused"),
			wantErr:       "failed to reconcile datasources",
			// The UIPlugin is reconciled after the datasources.
			absent: []client.Object{uiPlugin()},
		},
		{
			name:      "orphan delete fails while dashboards wait",
			vars:      rsNamespaceOn,
			objs:      []client.Object{persesDashboardCRDWithoutWebhook(), persesDatasourceCRD(), managedDashboard(addoncfg.AnalyticsNamespace, "acm-rs-pod-overview")},
			deleteErr: errors.NewServiceUnavailable("dashboard delete refused"),
			wantErr:   "failed to delete orphan dashboard",
			absent:    []client.Object{managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource"), uiPlugin()},
		},
		{
			name:           "dashboard write fails",
			vars:           rsNamespaceOn,
			objs:           []client.Object{persesDashboardCRD(), persesDatasourceCRD(), managedDashboard(addoncfg.AnalyticsNamespace, "acm-rs-pod-overview")},
			dashboardErr:   errors.NewServiceUnavailable("dashboard write refused"),
			wantErr:        "failed to reconcile dashboards",
			wantDashboards: true,
			absent:         []client.Object{managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource"), uiPlugin()},
			kept:           []client.Object{managedDashboard(addoncfg.AnalyticsNamespace, "acm-rs-pod-overview")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := newTestScheme()
			missing := func(kind string) bool { return slices.Contains(tt.noMatch, kind) }
			dashboardApplies, dashboardLists := 0, 0
			c := fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(append([]client.Object{hubStackAODC(tt.vars...)}, tt.objs...)...).
				WithInterceptorFuncs(interceptor.Funcs{
					Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
						kind := applyKind(obj)
						if missing(kind) {
							return persesNoKindMatch(kind)
						}
						if kind == "PersesDashboard" {
							// Count the write but skip it: the fake client cannot re-apply a dashboard.
							dashboardApplies++
							return tt.dashboardErr
						}
						if kind == "PersesDatasource" && tt.datasourceErr != nil {
							return tt.datasourceErr
						}
						return c.Apply(ctx, obj, opts...)
					},
					Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
						if _, ok := obj.(*persesv1.PersesDashboard); ok && tt.deleteErr != nil {
							return tt.deleteErr
						}
						return c.Delete(ctx, obj, opts...)
					},
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if gvk, err := c.GroupVersionKindFor(obj); err == nil && missing(gvk.Kind) {
							return persesNoKindMatch(gvk.Kind)
						}
						return c.Get(ctx, key, obj, opts...)
					},
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if _, ok := list.(*persesv1.PersesDashboardList); ok {
							dashboardLists++
						}
						if gvk, err := c.GroupVersionKindFor(list); err == nil && missing(strings.TrimSuffix(gvk.Kind, "List")) {
							return persesNoKindMatch(strings.TrimSuffix(gvk.Kind, "List"))
						}
						return c.List(ctx, list, opts...)
					},
				}).Build()
			keptVersions := make([]string, len(tt.kept))
			for i, obj := range tt.kept {
				require.True(t, exists(t, c, obj), "%T %s/%s must exist before the pass", obj, obj.GetNamespace(), obj.GetName())
				keptVersions[i] = obj.GetResourceVersion()
			}

			var logs []string
			r := &DefaultHubStackReconciler{
				Client:      c,
				Log:         funcr.New(func(_, args string) { logs = append(logs, args) }, funcr.Options{}),
				Scheme:      scheme,
				watchedGVKs: allGVKsRegistered(),
			}
			result, err := r.Reconcile(t.Context(), reconcile.Request{})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.NotErrorIs(t, err, cooresource.ErrPersesAPINotReady)
			} else {
				require.NoError(t, err)
				assert.Equal(t, 10*time.Second, result.RequeueAfter)
				assert.Contains(t, logs, `"level"=0 "msg"="waiting for Perses API" "reason"="`+tt.wantReason+`"`)
			}
			if tt.wantDashboards {
				assert.Positive(t, dashboardApplies, "the pass must apply dashboards")
			} else {
				assert.Zero(t, dashboardApplies, "no dashboard write while waiting")
			}
			if tt.noDashboardList {
				assert.Zero(t, dashboardLists, "no dashboard List while the dashboard CRD is missing or being deleted")
			}

			for _, obj := range tt.absent {
				assert.False(t, exists(t, c, obj), "%T %s/%s must not exist", obj, obj.GetNamespace(), obj.GetName())
			}
			for i, obj := range tt.kept {
				if assert.True(t, exists(t, c, obj), "%T %s/%s must stay", obj, obj.GetNamespace(), obj.GetName()) {
					assert.Equal(t, keptVersions[i], obj.GetResourceVersion(), "%T %s/%s must not change", obj, obj.GetNamespace(), obj.GetName())
				}
			}
			for _, obj := range tt.present {
				assert.True(t, exists(t, c, obj), "%T %s/%s must exist", obj, obj.GetNamespace(), obj.GetName())
			}
		})
	}
}

// TestReconcile_PrunedDashboardStillReconcilesOtherResources checks a pass whose
// first dashboard apply comes back without content. The pass stops applying
// dashboards, but it cleans up orphans with the full desired set and still
// applies the datasources.
func TestReconcile_PrunedDashboardStillReconcilesOtherResources(t *testing.T) {
	scheme := newTestScheme()
	aodc := hubStackAODC(
		addonv1beta1.CustomizedVariable{Name: addon.KeyRightSizingDelegated, Value: "true"},
		addonv1beta1.CustomizedVariable{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
		addonv1beta1.CustomizedVariable{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "enabled"},
	)
	orphan := managedDashboard(addoncfg.AnalyticsNamespace, "acm-rs-pod-overview")
	// Desired, and applied after the namespace dashboard.
	laterDesired := managedDashboard(addoncfg.AnalyticsNamespace, "acm-rightsizing-vm-overestimation")
	pruned := 0
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(aodc, persesDashboardCRD(), persesDatasourceCRD(), orphan, laterDesired).
		WithInterceptorFuncs(interceptor.Funcs{
			Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
				u, ok := obj.(interface {
					GetKind() string
					UnstructuredContent() map[string]any
				})
				if !ok || u.GetKind() != "PersesDashboard" {
					return c.Apply(ctx, obj, opts...)
				}
				unstructured.RemoveNestedField(u.UnstructuredContent(), "spec", "variables")
				unstructured.RemoveNestedField(u.UnstructuredContent(), "spec", "panels")
				pruned++
				return nil
			},
		}).Build()
	r := &DefaultHubStackReconciler{Client: c, Log: logr.Discard(), Scheme: scheme, watchedGVKs: allGVKsRegistered()}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Equal(t, 10*time.Second, result.RequeueAfter)
	assert.Equal(t, 1, pruned, "the pass must stop at the first pruned dashboard")
	assert.True(t, exists(t, c, managedDashboard(addoncfg.AnalyticsNamespace, laterDesired.Name)),
		"a desired dashboard after the pruned one must not be cleaned up")
	assert.False(t, exists(t, c, managedDashboard(addoncfg.AnalyticsNamespace, orphan.Name)), "the orphan must be deleted")
	assert.True(t, exists(t, c, managedDatasource(addoncfg.AnalyticsNamespace, "rbac-query-proxy-datasource")),
		"the datasource must be applied")
}

func TestReconcile_PersesWaitStopsWhenNoFeatureUsesPerses(t *testing.T) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(aodc, persesDashboardCRDWithoutWebhook(), persesDatasourceCRD()).Build()

	var logs []string
	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         funcr.New(func(_, args string) { logs = append(logs, args) }, funcr.Options{}),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Equal(t, 10*time.Second, result.RequeueAfter)
	assert.Equal(t, 1, countLogs(logs, "waiting for Perses API"))
	assert.Contains(t, logs, `"level"=0 "msg"="waiting for Perses API" "reason"="perses API not ready: `+
		`waiting for persesdashboards.perses.dev to configure webhook conversion for v1alpha1 writes"`)

	// Right-sizing is turned off before COO configures the conversion webhook.
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(aodc), aodc))
	aodc.Spec.CustomizedVariables = []addonv1beta1.CustomizedVariable{
		{Name: addon.KeyRightSizingDelegated, Value: "true"},
		{Name: addon.KeyPlatformNamespaceRightSizing, Value: "disabled"},
		{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "disabled"},
	}
	require.NoError(t, fakeClient.Update(t.Context(), aodc))

	result, err = r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)
	assert.Equal(t, 1, countLogs(logs, "stopped waiting for Perses API"))
	assert.Zero(t, countLogs(logs, "finished waiting for Perses API"), "the Perses API never became ready")
}

func TestPersesWaitLogging(t *testing.T) {
	var logs []string
	r := &DefaultHubStackReconciler{
		Log: funcr.New(func(_, args string) { logs = append(logs, args) }, funcr.Options{Verbosity: 1}),
	}

	r.endPersesWait(true)  // no wait yet: silent
	r.logPersesWait("a")   // the wait starts
	r.logPersesWait("a")   // same reason: V(1)
	r.logPersesWait("b")   // the reason changes
	r.endPersesWait(true)  // the API is ready
	r.endPersesWait(true)  // already ended: silent
	r.logPersesWait("b")   // a new wait starts
	r.endPersesWait(false) // no enabled feature uses Perses any more

	assert.Equal(t, []string{
		`"level"=0 "msg"="waiting for Perses API" "reason"="a"`,
		`"level"=1 "msg"="waiting for Perses API" "reason"="a"`,
		`"level"=0 "msg"="waiting for Perses API" "reason"="b"`,
		`"level"=0 "msg"="finished waiting for Perses API"`,
		`"level"=0 "msg"="waiting for Perses API" "reason"="b"`,
		`"level"=0 "msg"="stopped waiting for Perses API" "reason"="no enabled feature uses Perses"`,
	}, logs)
}

func TestReconcile_LoggingOnlyInstallsCOOOnHub(t *testing.T) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyPlatformLogsDefault, Value: "true"},
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(aodc, persesDashboardCRD(), persesDatasourceCRD()).Build()
	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         logr.Discard(),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)

	key := client.ObjectKey{Namespace: addoncfg.CooSubscriptionNamespace, Name: addoncfg.CooSubscriptionName}
	require.NoError(t, fakeClient.Get(t.Context(), key, &operatorsv1alpha1.Subscription{}))

	key = client.ObjectKey{Namespace: addoncfg.InstallNamespace, Name: "acm-logs"}
	require.NoError(t, fakeClient.Get(t.Context(), key, &persesv1.PersesDashboard{}))
	key.Name = "loki-datasource"
	require.NoError(t, fakeClient.Get(t.Context(), key, &persesv1.PersesDatasource{}))
	key.Name = "mcoa-perses-loki-client-tls"
	require.NoError(t, fakeClient.Get(t.Context(), key, &certmanagerv1.Certificate{}))

	plugin := &uiplugin.UIPlugin{}
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKey{Name: "monitoring"}, plugin))
	require.NotNil(t, plugin.Spec.Monitoring)
	require.NotNil(t, plugin.Spec.Monitoring.Perses)
	assert.True(t, plugin.Spec.Monitoring.Perses.Enabled)
	assert.Nil(t, plugin.Spec.Monitoring.ACM)
}

func TestReconcile_IncidentDetectionInstallsCOOOnHub(t *testing.T) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyPlatformIncidentDetection, Value: string(addon.UIPluginV1alpha1)},
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(aodc, persesDashboardCRD(), persesDatasourceCRD()).Build()

	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         logr.Discard(),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)

	// COO Subscription should be created on hub for incident detection
	sub := &operatorsv1alpha1.Subscription{}
	err = fakeClient.Get(t.Context(), types.NamespacedName{
		Name:      addoncfg.CooSubscriptionName,
		Namespace: addoncfg.CooSubscriptionNamespace,
	}, sub)
	require.NoError(t, err, "COO Subscription should exist when incident detection is enabled on hub")
	assert.Equal(t, addoncfg.CooSubscriptionChannel, sub.Spec.Channel)

	// Analytics namespace should be created
	ns := &corev1.Namespace{}
	err = fakeClient.Get(t.Context(), types.NamespacedName{Name: addoncfg.AnalyticsNamespace}, ns)
	require.NoError(t, err, "analytics namespace should exist when incident detection is enabled")

	// UIPlugin should be created with incidents enabled
	uip := &uiplugin.UIPlugin{}
	err = fakeClient.Get(t.Context(), client.ObjectKey{Name: "monitoring"}, uip)
	require.NoError(t, err, "UIPlugin should exist when incident detection is enabled")
	require.NotNil(t, uip.Spec.Monitoring)
	require.NotNil(t, uip.Spec.Monitoring.Incidents)
	assert.True(t, uip.Spec.Monitoring.Incidents.Enabled)
}

func TestReconcile_BuildOptionsError_ReturnsTerminalError(t *testing.T) {
	scheme := newTestScheme()
	invalidAODC := &addonv1beta1.AddOnDeploymentConfig{
		Name:      addoncfg.Name,
		Namespace: addoncfg.InstallNamespace,
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			ProxyConfig: addonv1beta1.ProxyConfig{
				HTTPProxy: "http://invalid proxy url with spaces",
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(invalidAODC).Build()

	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         logr.Discard(),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.Error(t, err)
	require.ErrorIs(t, err, reconcile.TerminalError(nil))
	require.ErrorIs(t, err, addoncfg.ErrInvalidProxyURL)
}

func TestReconcile_InvalidSubscriptionChannel_ReturnsTerminalError(t *testing.T) {
	scheme := newTestScheme()
	invalidSub := &operatorsv1alpha1.Subscription{
		Name:      addoncfg.CooSubscriptionName,
		Namespace: addoncfg.CooSubscriptionNamespace,
		Spec: &operatorsv1alpha1.SubscriptionSpec{
			Channel: "unsupported-channel",
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(invalidSub).Build()

	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         logr.Discard(),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.Error(t, err)
	require.ErrorIs(t, err, reconcile.TerminalError(nil))
	require.ErrorIs(t, err, addoncfg.ErrInvalidSubscriptionChannel)
}
