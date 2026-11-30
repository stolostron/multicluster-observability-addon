package defaulthubstack

import (
	"testing"
	"time"

	"github.com/go-logr/logr"
	operatorsv1 "github.com/operator-framework/api/pkg/operators/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	persesv1 "github.com/perses/perses-operator/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus/testutil"
	uiplugin "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	addonmetrics "github.com/stolostron/multicluster-observability-addon/internal/addon/metrics"
	cooresource "github.com/stolostron/multicluster-observability-addon/internal/coo/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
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
	_ = addonv1beta1.Install(scheme)
	_ = operatorsv1.AddToScheme(scheme)
	_ = operatorsv1alpha1.AddToScheme(scheme)
	_ = persesv1.AddToScheme(scheme)
	_ = uiplugin.AddToScheme(scheme)
	return scheme
}

func TestManagedByPredicate(t *testing.T) {
	managedObj := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				addoncfg.ManagedByK8sLabelKey: cooresource.ManagedByLabelValue,
			},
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
			ObjectMeta: metav1.ObjectMeta{
				Name:      addoncfg.Name,
				Namespace: addoncfg.InstallNamespace,
			},
		}
		assert.True(t, mcoaAODCPredicate.Create(event.CreateEvent{Object: obj}))
	})

	t.Run("rejects wrong name", func(t *testing.T) {
		obj := &addonv1beta1.AddOnDeploymentConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "wrong-name",
				Namespace: addoncfg.InstallNamespace,
			},
		}
		assert.False(t, mcoaAODCPredicate.Create(event.CreateEvent{Object: obj}))
	})

	t.Run("rejects wrong namespace", func(t *testing.T) {
		obj := &addonv1beta1.AddOnDeploymentConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name:      addoncfg.Name,
				Namespace: "wrong-ns",
			},
		}
		assert.False(t, mcoaAODCPredicate.Create(event.CreateEvent{Object: obj}))
	})

	t.Run("ignores update when generation is unchanged", func(t *testing.T) {
		oldObj := &addonv1beta1.AddOnDeploymentConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name:       addoncfg.Name,
				Namespace:  addoncfg.InstallNamespace,
				Generation: 1,
			},
		}
		newObj := &addonv1beta1.AddOnDeploymentConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name:       addoncfg.Name,
				Namespace:  addoncfg.InstallNamespace,
				Generation: 1,
			},
		}
		assert.False(t, mcoaAODCPredicate.Update(event.UpdateEvent{ObjectOld: oldObj, ObjectNew: newObj}))
	})

	t.Run("triggers update when generation changed", func(t *testing.T) {
		oldObj := &addonv1beta1.AddOnDeploymentConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name:       addoncfg.Name,
				Namespace:  addoncfg.InstallNamespace,
				Generation: 1,
			},
		}
		newObj := &addonv1beta1.AddOnDeploymentConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name:       addoncfg.Name,
				Namespace:  addoncfg.InstallNamespace,
				Generation: 2,
			},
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
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(aodc).Build()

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
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		},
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
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: "platformMetricsCollection", Value: "prometheusagent/v1alpha1"},
				{Name: "metricsHubHostname", Value: "https://the-hub.com"},
			},
		},
	}
	sub := &operatorsv1alpha1.Subscription{
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.CooSubscriptionName,
			Namespace: addoncfg.CooSubscriptionNamespace,
		},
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
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(aodc).Build()

	r := &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         logr.Discard(),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}

	result, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)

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

func TestReconcile_IncidentDetectionInstallsCOOOnHub(t *testing.T) {
	scheme := newTestScheme()
	aodc := &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonv1beta1.CustomizedVariable{
				{Name: addon.KeyPlatformIncidentDetection, Value: string(addon.UIPluginV1alpha1)},
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(aodc).Build()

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
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		},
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
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.CooSubscriptionName,
			Namespace: addoncfg.CooSubscriptionNamespace,
		},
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

// rightSizingKinds is the order of the values passed to assertRightSizingGauge.
var rightSizingKinds = []string{"namespace", "virtualization", "workload", "pod"}

func rightSizingDelegated(value string) addonv1beta1.CustomizedVariable {
	return addonv1beta1.CustomizedVariable{Name: addon.KeyRightSizingDelegated, Value: value}
}

// rightSizingKindVars sets the key of every right-sizing kind to value.
func rightSizingKindVars(value string) []addonv1beta1.CustomizedVariable {
	return []addonv1beta1.CustomizedVariable{
		{Name: addon.KeyPlatformNamespaceRightSizing, Value: value},
		{Name: addon.KeyPlatformVirtualizationRightSizing, Value: value},
		{Name: addon.KeyPlatformWorkloadRightSizing, Value: value},
		{Name: addon.KeyPlatformPodRightSizing, Value: value},
	}
}

func rightSizingAllOnVars() []addonv1beta1.CustomizedVariable {
	return append([]addonv1beta1.CustomizedVariable{rightSizingDelegated("true")}, rightSizingKindVars("enabled")...)
}

func rightSizingAODC(vars ...addonv1beta1.CustomizedVariable) *addonv1beta1.AddOnDeploymentConfig {
	return &addonv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.Name,
			Namespace: addoncfg.InstallNamespace,
		},
		Spec: addonv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: vars,
		},
	}
}

// newRightSizingGaugeReconciler resets the gauge and builds the reconciler on a fake client holding objs.
func newRightSizingGaugeReconciler(t *testing.T, objs ...client.Object) (*DefaultHubStackReconciler, client.Client) {
	t.Helper()
	addonmetrics.RightSizingRecommendationEnabled.Reset()
	t.Cleanup(addonmetrics.RightSizingRecommendationEnabled.Reset)

	scheme := newTestScheme()
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return &DefaultHubStackReconciler{
		Client:      fakeClient,
		Log:         logr.Discard(),
		Scheme:      scheme,
		watchedGVKs: allGVKsRegistered(),
	}, fakeClient
}

// assertRightSizingGauge checks the gauge for namespace, virtualization, workload and pod, in that order.
// It counts the series before reading them: WithLabelValues creates a missing series at 0, so a count
// taken after the reads would always be 4.
func assertRightSizingGauge(t *testing.T, want ...float64) {
	t.Helper()
	require.Len(t, want, len(rightSizingKinds))
	require.Equal(t, len(rightSizingKinds), testutil.CollectAndCount(addonmetrics.RightSizingRecommendationEnabled))
	for i, kind := range rightSizingKinds {
		got := testutil.ToFloat64(addonmetrics.RightSizingRecommendationEnabled.WithLabelValues(kind))
		assert.InDelta(t, want[i], got, 0.001, "kind %s", kind)
	}
}

// updateAODC replaces the spec of the MCOA AddOnDeploymentConfig.
func updateAODC(t *testing.T, c client.Client, spec addonv1beta1.AddOnDeploymentConfigSpec) {
	t.Helper()
	aodc := &addonv1beta1.AddOnDeploymentConfig{}
	require.NoError(t, c.Get(t.Context(), client.ObjectKey{Namespace: addoncfg.InstallNamespace, Name: addoncfg.Name}, aodc))
	aodc.Spec = spec
	require.NoError(t, c.Update(t.Context(), aodc))
}

// invalidProxyConfig is rejected by addon.BuildOptions, as in TestReconcile_BuildOptionsError_ReturnsTerminalError.
var invalidProxyConfig = addonv1beta1.ProxyConfig{HTTPProxy: "http://invalid proxy url with spaces"}

// MCOA's own default for missing kind keys: namespace and virtualization on, workload and pod off.
func TestReconcile_RightSizingGauge_MCOAFallbackWithoutKindKeys(t *testing.T) {
	r, _ := newRightSizingGaugeReconciler(t, rightSizingAODC(rightSizingDelegated("true")))

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 1, 1, 0, 0)
}

func TestReconcile_RightSizingGauge_NoDelegationKey(t *testing.T) {
	r, _ := newRightSizingGaugeReconciler(t, rightSizingAODC(rightSizingKindVars("enabled")...))

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 0, 0, 0, 0)
}

func TestReconcile_RightSizingGauge_AllOn(t *testing.T) {
	r, _ := newRightSizingGaugeReconciler(t, rightSizingAODC(rightSizingAllOnVars()...))

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 1, 1, 1, 1)
}

// rightSizingDelegated=false is only written while the MCO CR is being deleted.
func TestReconcile_RightSizingGauge_NotDelegated(t *testing.T) {
	vars := append([]addonv1beta1.CustomizedVariable{rightSizingDelegated("false")}, rightSizingKindVars("enabled")...)
	r, _ := newRightSizingGaugeReconciler(t, rightSizingAODC(vars...))

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 0, 0, 0, 0)
}

func TestReconcile_RightSizingGauge_NamespaceOff(t *testing.T) {
	r, _ := newRightSizingGaugeReconciler(t, rightSizingAODC(
		rightSizingDelegated("true"),
		addonv1beta1.CustomizedVariable{Name: addon.KeyPlatformNamespaceRightSizing, Value: "disabled"},
	))

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 0, 1, 0, 0)
}

// With the other rows, this gives every kind its own pattern of values, so a swapped kind label fails a test.
func TestReconcile_RightSizingGauge_WorkloadOnly(t *testing.T) {
	r, _ := newRightSizingGaugeReconciler(t, rightSizingAODC(
		rightSizingDelegated("true"),
		addonv1beta1.CustomizedVariable{Name: addon.KeyPlatformNamespaceRightSizing, Value: "disabled"},
		addonv1beta1.CustomizedVariable{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "disabled"},
		addonv1beta1.CustomizedVariable{Name: addon.KeyPlatformWorkloadRightSizing, Value: "enabled"},
		addonv1beta1.CustomizedVariable{Name: addon.KeyPlatformPodRightSizing, Value: "disabled"},
	))

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 0, 0, 1, 0)
}

func TestReconcile_RightSizingGauge_NoAODC(t *testing.T) {
	r, _ := newRightSizingGaugeReconciler(t)

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 0, 0, 0, 0)
}

func TestReconcile_RightSizingGauge_TurnedOff(t *testing.T) {
	r, c := newRightSizingGaugeReconciler(t, rightSizingAODC(rightSizingAllOnVars()...))

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 1, 1, 1, 1)

	updateAODC(t, c, addonv1beta1.AddOnDeploymentConfigSpec{
		CustomizedVariables: append([]addonv1beta1.CustomizedVariable{rightSizingDelegated("true")}, rightSizingKindVars("disabled")...),
	})
	_, err = r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 0, 0, 0, 0)
}

// The gauge is set before the COO check, so a COO problem does not stop it.
func TestReconcile_RightSizingGauge_WrongCOOChannel(t *testing.T) {
	invalidSub := &operatorsv1alpha1.Subscription{
		ObjectMeta: metav1.ObjectMeta{
			Name:      addoncfg.CooSubscriptionName,
			Namespace: addoncfg.CooSubscriptionNamespace,
		},
		Spec: &operatorsv1alpha1.SubscriptionSpec{
			Channel: "unsupported-channel",
		},
	}
	r, _ := newRightSizingGaugeReconciler(t, rightSizingAODC(rightSizingAllOnVars()...), invalidSub)

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.ErrorIs(t, err, addoncfg.ErrInvalidSubscriptionChannel)
	assertRightSizingGauge(t, 1, 1, 1, 1)
}

// A new pod whose first AODC is invalid has no series: Reconcile returns before setting the gauge.
func TestReconcile_RightSizingGauge_BadAODCNewPod(t *testing.T) {
	aodc := rightSizingAODC()
	aodc.Spec.ProxyConfig = invalidProxyConfig
	r, _ := newRightSizingGaugeReconciler(t, aodc)

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.ErrorIs(t, err, addoncfg.ErrInvalidProxyURL)
	// No other call on the vector: WithLabelValues would create the series.
	assert.Equal(t, 0, testutil.CollectAndCount(addonmetrics.RightSizingRecommendationEnabled))
}

// An invalid AODC keeps the last value. The invalid AODC has no right-sizing keys, so a gauge set from
// its options would read 0.
func TestReconcile_RightSizingGauge_BadAODCKeepsLastValue(t *testing.T) {
	r, c := newRightSizingGaugeReconciler(t, rightSizingAODC(rightSizingAllOnVars()...))

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assertRightSizingGauge(t, 1, 1, 1, 1)

	updateAODC(t, c, addonv1beta1.AddOnDeploymentConfigSpec{ProxyConfig: invalidProxyConfig})
	_, err = r.Reconcile(t.Context(), reconcile.Request{})
	require.ErrorIs(t, err, addoncfg.ErrInvalidProxyURL)
	assertRightSizingGauge(t, 1, 1, 1, 1)
}
