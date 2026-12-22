package helm

import (
	"slices"
	"testing"

	"github.com/go-logr/logr"
	ocinfrav1 "github.com/openshift/api/config/v1"
	loggingv1 "github.com/openshift/cluster-logging-operator/api/observability/v1"
	operatorsv1 "github.com/operator-framework/api/pkg/operators/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	uiplugin "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	"github.com/stolostron/multicluster-observability-addon/internal/addon/common"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	mconfig "github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/klog/v2"
	"open-cluster-management.io/addon-framework/pkg/addonfactory"
	"open-cluster-management.io/addon-framework/pkg/addonmanager/addontesting"
	"open-cluster-management.io/addon-framework/pkg/agent"
	addonutils "open-cluster-management.io/addon-framework/pkg/utils"
	addonapiv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	fakeaddon "open-cluster-management.io/api/client/addon/clientset/versioned/fake"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newImagesConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		Name:      mconfig.ImagesConfigMapObjKey.Name,
		Namespace: mconfig.ImagesConfigMapObjKey.Namespace,
		Data: map[string]string{
			"obo_prometheus_rhel9_operator": "quay.io/prometheus/obo-operator",
			"prometheus_config_reloader":    "quay.io/prometheus/config-reloader",
			"kube_rbac_proxy":               "quay.io/kube/rbac-proxy",
			"kube_state_metrics":            "quay.io/kube/kube-state-metrics",
			"node_exporter":                 "quay.io/kube/node-exporter",
			"prometheus":                    "quay.io/prometheus/prometheus",
			"endpoint_monitoring_operator":  "quay.io/stolostron/endpoint-monitoring-operator",
		},
	}
}

func newClusterVersion() *ocinfrav1.ClusterVersion {
	return &ocinfrav1.ClusterVersion{
		Name: "version",
		Spec: ocinfrav1.ClusterVersionSpec{
			ClusterID: "hub-cluster-id",
		},
	}
}

var (
	_ = loggingv1.AddToScheme(scheme.Scheme)
	_ = operatorsv1.AddToScheme(scheme.Scheme)
	_ = operatorsv1alpha1.AddToScheme(scheme.Scheme)
	_ = prometheusv1.AddToScheme(scheme.Scheme)
	_ = cooprometheusv1alpha1.AddToScheme(scheme.Scheme)
	_ = addonapiv1beta1.Install(scheme.Scheme)
	_ = apiextensionsv1.AddToScheme(scheme.Scheme)
	_ = uiplugin.AddToScheme(scheme.Scheme)
	_ = ocinfrav1.AddToScheme(scheme.Scheme)
	_ = workv1.Install(scheme.Scheme)
)

//nolint:staticcheck // fakeaddon.NewSimpleClientset is deprecated in client-go but open-cluster-management.io/api does not generate NewClientset
func newTestGetter(aodc *addonapiv1beta1.AddOnDeploymentConfig) addonutils.AddOnDeploymentConfigGetter {
	if aodc == nil {
		return addonutils.NewAddOnDeploymentConfigGetter(fakeaddon.NewSimpleClientset())
	}
	return addonutils.NewAddOnDeploymentConfigGetter(fakeaddon.NewSimpleClientset(aodc))
}

func Test_Supported_Vendors(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		managedClusterLabels  map[string]string
		addonDeploymentConfig []addonapiv1beta1.CustomizedVariable
		expectedObjects       bool
	}{
		{
			// Right-sizing auto-enables by default when no RS keys are present
			// in the ADC, so even an empty CustomizedVariables produces objects
			// (ClusterRole + RS resources).
			name: "ManagedCluster with correct labels but no configuration",
			managedClusterLabels: map[string]string{
				"vendor": "OpenShift",
			},
			addonDeploymentConfig: []addonapiv1beta1.CustomizedVariable{},
			expectedObjects:       true,
		},
		{
			name: "ManagedCluster with correct labels and platform log configuration",
			managedClusterLabels: map[string]string{
				"vendor": "OpenShift",
			},
			addonDeploymentConfig: []addonapiv1beta1.CustomizedVariable{
				{
					Name:  addon.KeyPlatformLogsCollection,
					Value: string(addon.ClusterLogForwarderV1),
				},
			},
			expectedObjects: true,
		},
		{
			name: "ManagedCluster with unsupported kube vendor",
			managedClusterLabels: map[string]string{
				"vendor": "foo",
			},
			addonDeploymentConfig: []addonapiv1beta1.CustomizedVariable{
				{
					Name:  addon.KeyPlatformLogsCollection,
					Value: string(addon.ClusterLogForwarderV1),
				},
			},
			expectedObjects: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				managedCluster        *clusterv1.ManagedCluster
				managedClusterAddOn   *addonapiv1beta1.ManagedClusterAddOn
				addOnDeploymentConfig *addonapiv1beta1.AddOnDeploymentConfig
			)

			managedCluster = addontesting.NewManagedCluster("cluster-1")
			managedCluster.Labels = tc.managedClusterLabels
			managedClusterAddOn = addontesting.NewAddon("test", "cluster-1")

			managedClusterAddOn.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{
				{
					Group:    "addon.open-cluster-management.io",
					Resource: "addondeploymentconfigs",
					DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
						Name:      "multicluster-observability-addon",
						Namespace: "open-cluster-management-observability",
					},
				},
				{
					Group:    "observability.openshift.io",
					Resource: "clusterlogforwarders",
					DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
						Namespace: "open-cluster-management-observability",
						Name:      "mcoa-instance",
					},
				},
			}

			addOnDeploymentConfig = &addonapiv1beta1.AddOnDeploymentConfig{
				Name:      "multicluster-observability-addon",
				Namespace: "open-cluster-management-observability",
				Spec: addonapiv1beta1.AddOnDeploymentConfigSpec{
					CustomizedVariables: tc.addonDeploymentConfig,
				},
			}

			clf := &loggingv1.ClusterLogForwarder{
				Name:      "mcoa-instance",
				Namespace: "open-cluster-management-observability",
				Spec: loggingv1.ClusterLogForwarderSpec{
					Inputs: []loggingv1.InputSpec{
						{
							Name:           "infra-logs",
							Infrastructure: &loggingv1.Infrastructure{},
						},
					},
					Outputs: []loggingv1.OutputSpec{
						{
							Name: "cluster-logs",
							Type: loggingv1.OutputTypeCloudwatch,
							Cloudwatch: &loggingv1.Cloudwatch{
								Authentication: &loggingv1.CloudwatchAuthentication{
									Type: loggingv1.CloudwatchAuthTypeAccessKey,
									AWSAccessKey: &loggingv1.CloudwatchAWSAccessKey{
										KeyId: loggingv1.SecretReference{
											SecretName: "static-authentication",
											Key:        "key",
										},
										KeySecret: loggingv1.SecretReference{
											SecretName: "static-authentication",
											Key:        "pass",
										},
									},
								},
							},
						},
					},
					Pipelines: []loggingv1.PipelineSpec{
						{
							Name:       "cluster-logs",
							InputRefs:  []string{"infra-logs", string(loggingv1.InputTypeAudit)},
							OutputRefs: []string{"cluster-logs"},
						},
					},
				},
			}

			staticCred := &corev1.Secret{
				Name:      "static-authentication",
				Namespace: "open-cluster-management-observability",
				Data: map[string][]byte{
					"key":  []byte("data"),
					"pass": []byte("data"),
				},
			}

			fakeKubeClient := fake.NewClientBuilder().
				WithScheme(scheme.Scheme).
				WithObjects(addOnDeploymentConfig, clf, staticCred, newImagesConfigMap(), newClusterVersion()).
				Build()

			loggingAgentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.McoaChartDir).
				WithGetValuesFuncs(GetValuesFunc(t.Context(), fakeKubeClient, newTestGetter(addOnDeploymentConfig), logr.Discard())).
				WithAgentRegistrationOption(&agent.RegistrationOption{}).
				WithScheme(scheme.Scheme).
				BuildHelmAgentAddon()
			if err != nil {
				klog.Fatalf("failed to build agent %v", err)
			}

			objects, err := loggingAgentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
			require.NoError(t, err)
			if tc.expectedObjects {
				require.NotEmpty(t, objects)
			} else {
				require.Empty(t, objects)
			}
		})
	}
}

// TestRSOnlyBothDisabled_ManifestsNotEmpty verifies that when the only platform
// features are right-sizing and both are explicitly disabled, the rendering
// pipeline still produces a non-empty manifest set (so the addon framework can
// prune stale ManifestWork content). No RS PrometheusRules should be rendered.
//
// This is a regression test for the ManifestWork staleness bug where disabling
// both RS features caused an empty render via the values.go early return,
// leaving stale PrometheusRules in the ManifestWork.
func TestRSOnlyBothDisabled_ManifestsNotEmpty(t *testing.T) {
	managedCluster := addontesting.NewManagedCluster("cluster-1")
	managedCluster.Labels = map[string]string{"vendor": "OpenShift"}

	managedClusterAddOn := addontesting.NewAddon("test", "cluster-1")
	managedClusterAddOn.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{
		{
			Group:    "addon.open-cluster-management.io",
			Resource: "addondeploymentconfigs",
			DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
				Name:      "multicluster-observability-addon",
				Namespace: "open-cluster-management-observability",
			},
		},
	}

	addOnDeploymentConfig := &addonapiv1beta1.AddOnDeploymentConfig{
		Name:      "multicluster-observability-addon",
		Namespace: "open-cluster-management-observability",
		Spec: addonapiv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonapiv1beta1.CustomizedVariable{
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "disabled"},
				{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "disabled"},
			},
		},
	}

	fakeKubeClient := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(addOnDeploymentConfig, newImagesConfigMap(), newClusterVersion()).
		Build()

	agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.McoaChartDir).
		WithGetValuesFuncs(GetValuesFunc(t.Context(), fakeKubeClient, newTestGetter(addOnDeploymentConfig), logr.Discard())).
		WithAgentRegistrationOption(&agent.RegistrationOption{}).
		WithScheme(scheme.Scheme).
		BuildHelmAgentAddon()
	require.NoError(t, err)

	objects, err := agentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
	require.NoError(t, err)

	// Manifests must be non-empty so the addon framework can compare and prune stale content
	require.NotEmpty(t, objects, "RS-only deployment with both disabled must still produce manifests for framework pruning")

	// No RS PrometheusRules should be rendered
	for _, obj := range objects {
		if obj.GetObjectKind().GroupVersionKind().Kind == "PrometheusRule" {
			t.Errorf("unexpected PrometheusRule in manifests when both RS features are disabled: %s", obj.GetObjectKind())
		}
	}
}

// TestRSOnlyMetricsCollectionMissing_NoMonitoringStack verifies that when only
// Right-Sizing variables are configured in the AddOnDeploymentConfig (and metrics
// collection variables are missing/disabled), the rendering pipeline does NOT render
// any PrometheusAgent, prometheus-operator Deployment, ScrapeConfigs, secrets, or
// unneeded NetworkPolicies.
func TestRSOnlyMetricsCollectionMissing_NoMonitoringStack(t *testing.T) {
	managedCluster := addontesting.NewManagedCluster("cluster-1")
	managedCluster.Labels = map[string]string{"vendor": "OpenShift"}

	managedClusterAddOn := addontesting.NewAddon("test", "cluster-1")
	managedClusterAddOn.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{
		{
			Group:    "addon.open-cluster-management.io",
			Resource: "addondeploymentconfigs",
			DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
				Name:      "multicluster-observability-addon",
				Namespace: "open-cluster-management-observability",
			},
		},
	}

	addOnDeploymentConfig := &addonapiv1beta1.AddOnDeploymentConfig{
		Name:      "multicluster-observability-addon",
		Namespace: "open-cluster-management-observability",
		Spec: addonapiv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonapiv1beta1.CustomizedVariable{
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
				{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "enabled"},
			},
		},
	}

	fakeKubeClient := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(addOnDeploymentConfig, newImagesConfigMap(), newClusterVersion()).
		Build()

	agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.McoaChartDir).
		WithGetValuesFuncs(GetValuesFunc(t.Context(), fakeKubeClient, newTestGetter(addOnDeploymentConfig), logr.Discard())).
		WithAgentRegistrationOption(&agent.RegistrationOption{}).
		WithScheme(scheme.Scheme).
		BuildHelmAgentAddon()
	require.NoError(t, err)

	objects, err := agentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
	require.NoError(t, err)
	require.NotEmpty(t, objects)

	for _, obj := range objects {
		gvk := obj.GetObjectKind().GroupVersionKind()
		name := ""
		if metaObj, ok := obj.(metav1.Object); ok {
			name = metaObj.GetName()
		}

		if gvk.Kind == "PrometheusAgent" {
			t.Errorf("unexpected PrometheusAgent rendered when metrics collection is missing: %s", name)
		}
		if gvk.Kind == "Deployment" && name == "prometheus-operator" {
			t.Errorf("unexpected prometheus-operator Deployment rendered when metrics collection is missing")
		}
		if gvk.Kind == "NetworkPolicy" && (name == "platform-metrics-collector" || name == "prometheus-operator") {
			t.Errorf("unexpected NetworkPolicy %s rendered when metrics collection is missing", name)
		}
		if gvk.Kind == "ScrapeConfig" {
			t.Errorf("unexpected ScrapeConfig %s rendered when metrics collection is missing", name)
		}
	}
}

func TestRSOnlyNonOpenShiftRendersEndpointOperatorForHealthProbe(t *testing.T) {
	managedCluster := addontesting.NewManagedCluster("cluster-1")
	managedCluster.Labels = map[string]string{"vendor": "GKE"}

	managedClusterAddOn := addontesting.NewAddon("test", "cluster-1")
	managedClusterAddOn.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{{
		Group:    "addon.open-cluster-management.io",
		Resource: "addondeploymentconfigs",
		DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
			Name:      "multicluster-observability-addon",
			Namespace: "open-cluster-management-observability",
		},
	}}

	addOnDeploymentConfig := &addonapiv1beta1.AddOnDeploymentConfig{
		Name:      "multicluster-observability-addon",
		Namespace: "open-cluster-management-observability",
		Spec: addonapiv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonapiv1beta1.CustomizedVariable{
				{Name: addon.KeyRightSizingDelegated, Value: "true"},
				{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
				{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "enabled"},
			},
		},
	}

	fakeKubeClient := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(addOnDeploymentConfig, newImagesConfigMap(), newClusterVersion()).
		Build()

	agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.McoaChartDir).
		WithGetValuesFuncs(GetValuesFunc(t.Context(), fakeKubeClient, newTestGetter(addOnDeploymentConfig), logr.Discard())).
		WithAgentRegistrationOption(&agent.RegistrationOption{}).
		WithScheme(scheme.Scheme).
		BuildHelmAgentAddon()
	require.NoError(t, err)

	objects, err := agentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
	require.NoError(t, err)

	foundEndpointOperator := false
	for _, obj := range objects {
		switch typed := obj.(type) {
		case *appsv1.Deployment:
			if typed.Name == addoncfg.EndpointMonitoringOperatorDeployment {
				foundEndpointOperator = true
			}
		case *prometheusv1.PrometheusRule:
			t.Errorf("unexpected right-sizing PrometheusRule on GKE: %s", typed.Name)
		case *cooprometheusv1alpha1.PrometheusAgent:
			t.Errorf("unexpected PrometheusAgent with metrics collection disabled: %s", typed.Name)
		}
	}
	require.True(t, foundEndpointOperator, "the endpoint operator deployment must supply health feedback")
}

// TestWorkAgentClusterRole_COOWriteAuthorization verifies that the ClusterRole
// aggregated into the klusterlet work agent grants the virtual-group permissions
// COO admission requires for writes and deletes on its protected CRs, otherwise
// ManifestWork applies and pruning of PrometheusAgents are denied.
func TestWorkAgentClusterRole_COOWriteAuthorization(t *testing.T) {
	managedCluster := addontesting.NewManagedCluster("cluster-1")
	managedCluster.Labels = map[string]string{"vendor": "OpenShift"}

	managedClusterAddOn := addontesting.NewAddon("test", "cluster-1")
	managedClusterAddOn.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{{
		Group:    "addon.open-cluster-management.io",
		Resource: "addondeploymentconfigs",
		DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
			Name:      "multicluster-observability-addon",
			Namespace: "open-cluster-management-observability",
		},
	}}

	addOnDeploymentConfig := &addonapiv1beta1.AddOnDeploymentConfig{
		Name:      "multicluster-observability-addon",
		Namespace: "open-cluster-management-observability",
	}

	fakeKubeClient := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(addOnDeploymentConfig, newImagesConfigMap(), newClusterVersion()).
		Build()

	agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.McoaChartDir).
		WithGetValuesFuncs(GetValuesFunc(t.Context(), fakeKubeClient, newTestGetter(addOnDeploymentConfig), logr.Discard())).
		WithAgentRegistrationOption(&agent.RegistrationOption{}).
		WithScheme(scheme.Scheme).
		BuildHelmAgentAddon()
	require.NoError(t, err)

	objects, err := agentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
	require.NoError(t, err)

	var workAgentRole *rbacv1.ClusterRole
	for _, obj := range objects {
		if cr, ok := obj.(*rbacv1.ClusterRole); ok && cr.Name == "open-cluster-management:multicluster-observability-addon:klusterlet-work:agent" {
			workAgentRole = cr
		}
	}
	require.NotNil(t, workAgentRole, "work agent ClusterRole must be rendered")
	require.Equal(t, "true", workAgentRole.Labels["open-cluster-management.io/aggregate-to-work"])

	allowed := func(resource, verb string) bool {
		return slices.ContainsFunc(workAgentRole.Rules, func(r rbacv1.PolicyRule) bool {
			return slices.Contains(r.APIGroups, "authorization.observability.openshift.io") &&
				slices.Contains(r.Resources, resource) && slices.Contains(r.Verbs, verb) && len(r.ResourceNames) == 0
		})
	}
	// RBAC never matches a subresource through its parent resource, so the
	// /crossnamespace scopes must be granted explicitly.
	for _, resource := range []string{"prometheusagents", "prometheusagents/crossnamespace"} {
		for _, verb := range []string{"create", "update", "delete"} {
			require.Truef(t, allowed(resource, verb), "missing %s on %s.authorization.observability.openshift.io", verb, resource)
		}
	}
	// COO checks updates against the existing stack's scope, even for a remote-write patch.
	for _, resource := range []string{"monitoringstacks", "monitoringstacks/crossnamespace", "monitoringstacks/clusterrolebindings"} {
		require.Truef(t, allowed(resource, "update"), "missing virtual update on %s", resource)
		for _, verb := range []string{"create", "delete", "patch"} {
			require.Falsef(t, allowed(resource, verb), "unexpected virtual %s on %s", verb, resource)
		}
	}
}

func TestGetValuesFunc_NetworkPolicies(t *testing.T) {
	for _, tc := range []struct {
		name                string
		mch                 *unstructured.Unstructured
		expectNetworkPolicy bool
	}{
		{
			name: "MCH with networkPolicies enabled true renders NetworkPolicy",
			mch: func() *unstructured.Unstructured {
				mch := common.NewMultiClusterHub()
				mch.SetName("multiclusterhub")
				mch.SetNamespace("open-cluster-management")
				require.NoError(t, unstructured.SetNestedField(mch.Object, true, "spec", "networkPolicies", "enabled"))
				return mch
			}(),
			expectNetworkPolicy: true,
		},
		{
			name: "MCH with networkPolicies enabled false renders no NetworkPolicy",
			mch: func() *unstructured.Unstructured {
				mch := common.NewMultiClusterHub()
				mch.SetName("multiclusterhub")
				mch.SetNamespace("open-cluster-management")
				require.NoError(t, unstructured.SetNestedField(mch.Object, false, "spec", "networkPolicies", "enabled"))
				return mch
			}(),
			expectNetworkPolicy: false,
		},
		{
			name:                "No MCH renders no NetworkPolicy",
			mch:                 nil,
			expectNetworkPolicy: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			managedCluster := addontesting.NewManagedCluster("cluster-1")
			managedCluster.Labels = map[string]string{"vendor": "GKE"}

			managedClusterAddOn := addontesting.NewAddon("test", "cluster-1")
			managedClusterAddOn.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{{
				Group:    "addon.open-cluster-management.io",
				Resource: "addondeploymentconfigs",
				DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
					Name:      "multicluster-observability-addon",
					Namespace: "open-cluster-management-observability",
				},
			}}

			addOnDeploymentConfig := &addonapiv1beta1.AddOnDeploymentConfig{
				Name:      "multicluster-observability-addon",
				Namespace: "open-cluster-management-observability",
				Spec: addonapiv1beta1.AddOnDeploymentConfigSpec{
					CustomizedVariables: []addonapiv1beta1.CustomizedVariable{
						{Name: addon.KeyRightSizingDelegated, Value: "true"},
						{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
						{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "enabled"},
					},
				},
			}

			objs := []client.Object{addOnDeploymentConfig, newImagesConfigMap(), newClusterVersion()}
			if tc.mch != nil {
				objs = append(objs, tc.mch)
			}

			fakeKubeClient := fake.NewClientBuilder().
				WithScheme(scheme.Scheme).
				WithObjects(objs...).
				Build()

			agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.McoaChartDir).
				WithGetValuesFuncs(GetValuesFunc(t.Context(), fakeKubeClient, newTestGetter(addOnDeploymentConfig), logr.Discard())).
				WithAgentRegistrationOption(&agent.RegistrationOption{}).
				WithScheme(scheme.Scheme).
				BuildHelmAgentAddon()
			require.NoError(t, err)

			objects, err := agentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
			require.NoError(t, err)

			var netPolicies []string
			for _, obj := range objects {
				if obj.GetObjectKind().GroupVersionKind().Kind == "NetworkPolicy" {
					if metaObj, ok := obj.(metav1.Object); ok {
						netPolicies = append(netPolicies, metaObj.GetName())
					}
				}
			}

			if tc.expectNetworkPolicy {
				require.Contains(t, netPolicies, "endpoint-monitoring-operator")
			} else {
				require.Empty(t, netPolicies)
			}
		})
	}
}
