package integration

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	operatorsv1 "github.com/operator-framework/api/pkg/operators/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	persesv1 "github.com/perses/perses-operator/api/v1alpha1"
	uiplugin "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/controllers/defaulthubstack"
	cooresource "github.com/stolostron/multicluster-observability-addon/internal/coo/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func startDefaultHubStackManager(ctx context.Context, t *testing.T, testEnv *TestEnv) ctrl.Manager {
	t.Helper()

	testLogger := testr.New(t)
	ctrl.SetLogger(testLogger)

	disableNameValidation := true
	mgr, err := ctrl.NewManager(testEnv.Cfg, ctrl.Options{
		Scheme: testEnv.Scheme,
		Cache:  NewTestCacheOptions(),
		Metrics: metricsserver.Options{
			BindAddress: "0",
		},
		Controller: config.Controller{
			SkipNameValidation: &disableNameValidation,
		},
		Logger: testLogger,
	})
	require.NoError(t, err)

	require.NoError(t, defaulthubstack.SetupWithManager(mgr, testLogger))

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
	return mgr
}

// TestDefaultHubStack_LifecycleAndDynamicWatchSelfHealing verifies DefaultHubStackReconciler
// against a real API server and controller-runtime Manager with ReaderFailOnMissingInformer enabled:
//  1. Provisioning COO operator resources (Namespace, OperatorGroup, Subscription), analytics Namespace,
//     PersesDatasources, PersesDashboards (including cardinality dashboards triggered via OnlyMetadata
//     ConfigMap watch + APIReader), and UIPlugin via Server-Side Apply.
//  2. Dynamic watch registration (registerDynamicWatches) and self-healing when a managed UIPlugin
//     or PersesDatasource is deleted externally.
//  3. Feature disablement cleanup of managed resources (cached Client for watched resources,
//     APIReader for unwatched Namespace and OperatorGroup) and orphan dashboards while
//     preserving user-created dashboards.
func TestDefaultHubStack_LifecycleAndDynamicWatchSelfHealing(t *testing.T) {
	testEnv := SetupTestEnv(t)
	ctx := t.Context()

	setupTestNamespace(ctx, t, testEnv.K8sClient, addoncfg.InstallNamespace)
	startDefaultHubStackManager(ctx, t, testEnv)

	// 1. Create cardinality rules ConfigMap (watched with builder.OnlyMetadata, read via APIReader)
	cardinalityCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "thanos-ruler-custom-rules",
			Namespace: addoncfg.InstallNamespace,
		},
		Data: map[string]string{
			"custom_rules.yaml": "record: cluster:cardinality:sum",
		},
	}
	require.NoError(t, testEnv.K8sClient.Create(ctx, cardinalityCM))

	// 2. Create AddOnDeploymentConfig enabling platform metrics UI, incident detection, and right-sizing
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyPlatformMetricsCollection, Value: string(addon.PrometheusAgentV1alpha1)},
				{Name: addon.KeyPlatformMetricsUI, Value: string(addon.UIPluginV1alpha1)},
				{Name: addon.KeyMetricsHubHostname, Value: "https://thanos-querier.example.com"},
				{Name: addon.KeyPlatformIncidentDetection, Value: string(addon.UIPluginV1alpha1)},
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
			},
		},
	}
	require.NoError(t, testEnv.K8sClient.Create(ctx, aodc))

	// 3. Verify COO operator installation (Namespace, OperatorGroup, Subscription) and analytics Namespace
	require.Eventually(t, func() bool {
		sub := &operatorsv1alpha1.Subscription{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{
			Name:      addoncfg.CooSubscriptionName,
			Namespace: addoncfg.CooSubscriptionNamespace,
		}, sub); err != nil {
			return false
		}
		og := &operatorsv1.OperatorGroup{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{
			Name:      addoncfg.CooSubscriptionNamespace,
			Namespace: addoncfg.CooSubscriptionNamespace,
		}, og); err != nil {
			return false
		}
		analyticsNS := &corev1.Namespace{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{Name: addoncfg.AnalyticsNamespace}, analyticsNS); err != nil {
			return false
		}
		return sub.Spec != nil && sub.Spec.Channel == addoncfg.CooSubscriptionChannel
	}, 15*time.Second, 200*time.Millisecond, "expected COO Subscription, OperatorGroup, and analytics Namespace to be provisioned")

	// 4. Verify UIPlugin, PersesDatasources, and PersesDashboards (including cardinality and analytics dashboards)
	var initialUIPluginUID types.UID
	var initialDSUID types.UID
	dsKey := types.NamespacedName{
		Name:      "rbac-query-proxy-datasource",
		Namespace: addoncfg.InstallNamespace,
	}
	require.Eventually(t, func() bool {
		uip := &uiplugin.UIPlugin{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{Name: "monitoring"}, uip); err != nil {
			return false
		}
		if uip.Spec.Monitoring == nil ||
			uip.Spec.Monitoring.Perses == nil || !uip.Spec.Monitoring.Perses.Enabled ||
			uip.Spec.Monitoring.ACM == nil || !uip.Spec.Monitoring.ACM.Enabled ||
			uip.Spec.Monitoring.Incidents == nil || !uip.Spec.Monitoring.Incidents.Enabled {
			return false
		}
		initialUIPluginUID = uip.UID

		ds := &persesv1.PersesDatasource{}
		if err := testEnv.K8sClient.Get(ctx, dsKey, ds); err != nil {
			return false
		}
		initialDSUID = ds.UID

		analyticsDS := &persesv1.PersesDatasource{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{
			Name:      "rbac-query-proxy-datasource",
			Namespace: addoncfg.AnalyticsNamespace,
		}, analyticsDS); err != nil {
			return false
		}

		// Verify cardinality dashboard was provisioned (proving ConfigMap APIReader path succeeded)
		cardDB := &persesv1.PersesDashboard{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{
			Name:      "acm-metrics-cardinality-overview",
			Namespace: addoncfg.InstallNamespace,
		}, cardDB); err != nil {
			return false
		}

		// Verify analytics dashboards were provisioned in analytics namespace
		analyticsDBList := &persesv1.PersesDashboardList{}
		if err := testEnv.K8sClient.List(ctx, analyticsDBList, client.InNamespace(addoncfg.AnalyticsNamespace)); err != nil {
			return false
		}
		return len(analyticsDBList.Items) > 0
	}, 20*time.Second, 250*time.Millisecond, "expected UIPlugin, PersesDatasources, cardinality dashboard, and analytics dashboards to be created")

	// 5. Verify Dynamic Watch Self-Healing: deleting a managed UIPlugin and PersesDatasource
	// triggers the dynamically registered watches and recreates them via Server-Side Apply.
	uipToDelete := &uiplugin.UIPlugin{ObjectMeta: metav1.ObjectMeta{Name: "monitoring"}}
	require.NoError(t, testEnv.K8sClient.Delete(ctx, uipToDelete))

	dsToDelete := &persesv1.PersesDatasource{
		ObjectMeta: metav1.ObjectMeta{
			Name:      dsKey.Name,
			Namespace: dsKey.Namespace,
		},
	}
	require.NoError(t, testEnv.K8sClient.Delete(ctx, dsToDelete))

	require.Eventually(t, func() bool {
		uip := &uiplugin.UIPlugin{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{Name: "monitoring"}, uip); err != nil {
			return false
		}
		ds := &persesv1.PersesDatasource{}
		if err := testEnv.K8sClient.Get(ctx, dsKey, ds); err != nil {
			return false
		}
		return uip.UID != initialUIPluginUID && ds.UID != initialDSUID &&
			uip.Labels[addoncfg.ManagedByK8sLabelKey] == cooresource.ManagedByLabelValue
	}, 15*time.Second, 200*time.Millisecond, "expected dynamically watched UIPlugin and PersesDatasource to be self-healed after deletion")

	// 6. Seed a user-created PersesDashboard (without MCOA managed-by label or known name)
	// and verify feature disablement cleans up all MCOA-managed resources while preserving the user dashboard.
	userDashboard := &persesv1.PersesDashboard{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "user-custom-dashboard",
			Namespace: addoncfg.InstallNamespace,
		},
	}
	require.NoError(t, testEnv.K8sClient.Create(ctx, userDashboard))

	require.NoError(t, testEnv.K8sClient.Get(ctx, client.ObjectKeyFromObject(aodc), aodc))
	aodc.Spec.CustomizedVariables = nil
	require.NoError(t, testEnv.K8sClient.Update(ctx, aodc))

	require.Eventually(t, func() bool {
		// UIPlugin should be deleted
		uip := &uiplugin.UIPlugin{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{Name: "monitoring"}, uip); !apierrors.IsNotFound(err) {
			return false
		}

		// Datasources should be deleted
		if err := testEnv.K8sClient.Get(ctx, dsKey, &persesv1.PersesDatasource{}); !apierrors.IsNotFound(err) {
			return false
		}

		// COO Subscription and OperatorGroup should be deleted
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{
			Name:      addoncfg.CooSubscriptionName,
			Namespace: addoncfg.CooSubscriptionNamespace,
		}, &operatorsv1alpha1.Subscription{}); !apierrors.IsNotFound(err) {
			return false
		}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{
			Name:      addoncfg.CooSubscriptionNamespace,
			Namespace: addoncfg.CooSubscriptionNamespace,
		}, &operatorsv1.OperatorGroup{}); !apierrors.IsNotFound(err) {
			return false
		}

		// Analytics namespace should be deleted (or terminating in envtest since namespace controller is absent)
		analyticsNS := &corev1.Namespace{}
		if err := testEnv.K8sClient.Get(ctx, types.NamespacedName{Name: addoncfg.AnalyticsNamespace}, analyticsNS); err == nil {
			if analyticsNS.DeletionTimestamp.IsZero() {
				return false
			}
		} else if !apierrors.IsNotFound(err) {
			return false
		}

		// Only the user-created dashboard should remain in the install namespace
		dbList := &persesv1.PersesDashboardList{}
		if err := testEnv.K8sClient.List(ctx, dbList, client.InNamespace(addoncfg.InstallNamespace)); err != nil {
			return false
		}
		return len(dbList.Items) == 1 && slices.ContainsFunc(dbList.Items, func(d persesv1.PersesDashboard) bool {
			return d.Name == userDashboard.Name
		})
	}, 20*time.Second, 250*time.Millisecond, "expected all MCOA-managed hub resources to be cleaned up and user dashboard preserved")
}

// staleCRDReader answers reads of one CRD with a saved copy: the CRD as a
// reconciler saw it before the API server applied an update.
type staleCRDReader struct {
	client.Reader
	crd *apiextensionsv1.CustomResourceDefinition
}

func (s staleCRDReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if out, ok := obj.(*apiextensionsv1.CustomResourceDefinition); ok && key.Name == s.crd.Name {
		s.crd.DeepCopyInto(out)
		return nil
	}
	return s.Reader.Get(ctx, key, obj, opts...)
}

// updateCRD changes the named CRD on the API server.
func updateCRD(t testing.TB, c client.Client, name string, mutate func(*apiextensionsv1.CustomResourceDefinition)) {
	t.Helper()
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := c.Get(t.Context(), client.ObjectKey{Name: name}, crd); err != nil {
			return err
		}
		mutate(crd)
		return c.Update(t.Context(), crd)
	}))
}

// waitForDashboardContent polls a server-side dry-run apply of a v1alpha1
// dashboard until the API server keeps its content (keep) or drops it. The API
// server serves a CRD update only after a short delay.
func waitForDashboardContent(t testing.TB, c client.Client, keep bool) {
	t.Helper()
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		probe := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "perses.dev/v1alpha1",
			"kind":       "PersesDashboard",
			"metadata":   map[string]any{"name": "conversion-probe", "namespace": addoncfg.InstallNamespace},
			"spec": map[string]any{
				"display":   map[string]any{"name": "probe"},
				"duration":  "1h",
				"variables": []any{map[string]any{"kind": "TextVariable", "spec": map[string]any{"name": "v", "value": "x"}}},
				"panels": map[string]any{"p": map[string]any{"kind": "Panel", "spec": map[string]any{
					"display": map[string]any{"name": "p"},
					"plugin":  map[string]any{"kind": "Markdown", "spec": map[string]any{"text": "x"}},
				}}},
			},
		}}
		if !assert.NoError(collect, c.Apply(t.Context(), client.ApplyConfigurationFromUnstructured(probe),
			client.FieldOwner("conversion-probe"), client.ForceOwnership, client.DryRunAll)) {
			return
		}
		_, kept, _ := unstructured.NestedFieldNoCopy(probe.Object, "spec", "panels")
		assert.Equal(collect, keep, kept, "dry-run apply kept spec.panels")
	}, 30*time.Second, 100*time.Millisecond)
}

// TestDefaultHubStack_RefillsPrunedDashboard checks that the hub reconciler
// repairs a dashboard that the API server stored without its content. That
// happens when OLM removes the COO CSV: the dashboard CRD keeps v1alpha2 as its
// storage version, OLM sets conversion None, and a v1alpha1 write loses the
// fields that v1alpha2 keeps at other paths. A reconciler that has not seen the
// CRD update yet still writes.
//
// The test stands in for parts of a hub that envtest cannot run:
//   - A minimal v1alpha2 storage version with conversion None stands in for the
//     COO CRD after the CSV removal. It keeps only spec.config, so the API
//     server drops the v1alpha1 dashboard content.
//   - Pass 1 reads a stale copy of the CRD (v1alpha1 storage), so the readiness
//     check passes and the write goes through.
//   - v1alpha1 as the storage version again stands in for the COO conversion
//     webhook coming back: the API server keeps the content.
func TestDefaultHubStack_RefillsPrunedDashboard(t *testing.T) {
	testEnv := SetupTestEnv(t)
	ctx := t.Context()
	c := testEnv.K8sClient
	setupTestNamespace(ctx, t, c, addoncfg.InstallNamespace)

	const (
		crdName = "persesdashboards.perses.dev"
		// Namespace right-sizing builds the first dashboard the pass applies.
		prunedName = "acm-rs-namespace-overview"
		// Virtualization right-sizing builds dashboards applied after it.
		laterName = "acm-rightsizing-vm-overestimation"
	)
	opts, err := addon.BuildOptions(&addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{Name: addoncfg.Name, Namespace: addoncfg.InstallNamespace},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{CustomizedVariables: []addonv1beta1.CustomizedVariable{
			{Name: addon.KeyRightSizingDelegated, Value: "true"},
			{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
			{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "enabled"},
		}},
	})
	require.NoError(t, err)
	getDashboard := func(t testing.TB, name string) *persesv1.PersesDashboard {
		t.Helper()
		db := &persesv1.PersesDashboard{}
		require.NoError(t, c.Get(t.Context(), client.ObjectKey{Namespace: addoncfg.AnalyticsNamespace, Name: name}, db))
		return db
	}

	staleCRD := &apiextensionsv1.CustomResourceDefinition{}
	require.NoError(t, c.Get(ctx, client.ObjectKey{Name: crdName}, staleCRD))
	updateCRD(t, c, crdName, func(crd *apiextensionsv1.CustomResourceDefinition) {
		for i := range crd.Spec.Versions {
			crd.Spec.Versions[i].Storage = false
		}
		crd.Spec.Versions = append(crd.Spec.Versions, apiextensionsv1.CustomResourceDefinitionVersion{
			Name: "v1alpha2", Served: true, Storage: true,
			Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
				Type:     "object",
				Required: []string{"spec"},
				Properties: map[string]apiextensionsv1.JSONSchemaProps{
					"spec": {Type: "object", Required: []string{"config"}, Properties: map[string]apiextensionsv1.JSONSchemaProps{
						"config": {Type: "object", XPreserveUnknownFields: ptr.To(true)},
					}},
					"status": {Type: "object", XPreserveUnknownFields: ptr.To(true)},
				},
			}},
		})
		crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{Strategy: apiextensionsv1.NoneConverter}
	})
	waitForDashboardContent(t, c, false)

	stale := &cooresource.HubResourceReconciler{
		Client:    c,
		APIReader: staleCRDReader{Reader: c, crd: staleCRD},
		Logger:    testr.New(t),
		Opts:      opts,
	}
	require.ErrorIs(t, stale.Reconcile(ctx, false, true), cooresource.ErrPersesAPINotReady,
		"an apply response without content must be a wait")
	stored := getDashboard(t, prunedName)
	require.Empty(t, stored.Spec.Variables, "the API server must store the dashboard without its content")
	require.Empty(t, stored.Spec.Panels, "the API server must store the dashboard without its content")
	err = c.Get(ctx, client.ObjectKey{Namespace: addoncfg.AnalyticsNamespace, Name: laterName}, &persesv1.PersesDashboard{})
	require.True(t, apierrors.IsNotFound(err), "the pass must stop at the first dashboard without content: %v", err)

	updateCRD(t, c, crdName, func(crd *apiextensionsv1.CustomResourceDefinition) {
		for i := range crd.Spec.Versions {
			crd.Spec.Versions[i].Storage = crd.Spec.Versions[i].Name == persesv1.GroupVersion.Version
		}
	})
	waitForDashboardContent(t, c, true)

	r := &cooresource.HubResourceReconciler{Client: c, APIReader: c, Logger: testr.New(t), Opts: opts}
	require.NoError(t, r.Reconcile(ctx, false, true))
	refilled := getDashboard(t, prunedName)
	assert.NotEmpty(t, refilled.Spec.Variables, "the next pass must refill the stored dashboard")
	assert.NotEmpty(t, refilled.Spec.Panels, "the next pass must refill the stored dashboard")
	assert.NotEmpty(t, refilled.Spec.Layouts, "the next pass must refill the stored dashboard")
	assert.Equal(t, stored.UID, refilled.UID, "the dashboard must be updated in place")
	assert.Equal(t, stored.Generation+1, refilled.Generation, "one update must refill the dashboard")
	assert.NotEmpty(t, getDashboard(t, laterName).Spec.Panels, "the next pass must apply the dashboards after it")
}
