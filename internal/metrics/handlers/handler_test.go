package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	configv1 "github.com/openshift/api/config/v1"
	routev1 "github.com/openshift/api/route/v1"
	hyperv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	clusterinfov1beta1 "github.com/stolostron/cluster-lifecycle-api/clusterinfo/v1beta1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	intstr "k8s.io/apimachinery/pkg/util/intstr"
	kubescheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	addonapiv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

var errAccessDenied = errors.New("access denied")

func TestBuildOptions(t *testing.T) {
	t.Setenv("UNIT_TEST", "true")
	const (
		hubNamespace = "test-hub-namespace"
		spokeName    = "test-spoke"
		clusterID    = "test-cluster-id"
	)

	// Setup scheme
	scheme := runtime.NewScheme()
	require.NoError(t, kubescheme.AddToScheme(scheme))
	require.NoError(t, configv1.AddToScheme(scheme))
	require.NoError(t, routev1.AddToScheme(scheme))
	require.NoError(t, cooprometheusv1alpha1.AddToScheme(scheme))
	require.NoError(t, cooprometheusv1.AddToScheme(scheme))
	require.NoError(t, prometheusv1.AddToScheme(scheme))
	require.NoError(t, clusterv1.Install(scheme))
	require.NoError(t, addonapiv1beta1.Install(scheme))
	require.NoError(t, hyperv1.AddToScheme(scheme))
	require.NoError(t, workv1.Install(scheme))

	platformAgent := &cooprometheusv1alpha1.PrometheusAgent{
		Name:      "test-prometheus-agent",
		Namespace: hubNamespace,
		Labels:    config.PlatformPrometheusMatchLabels,
		Spec: cooprometheusv1alpha1.PrometheusAgentSpec{
			CommonPrometheusFields: cooprometheusv1.CommonPrometheusFields{
				LogLevel:   "debug",
				ConfigMaps: []string{"test-haproxy-config"},
				RemoteWrite: []cooprometheusv1.RemoteWriteSpec{
					{
						Name: ptr.To(config.RemoteWriteCfgName),
					},
				},
				Secrets: []string{config.ClientCertSecretName, config.HubCASecretName},
			},
		},
	}

	platformHAProxyCM := &corev1.ConfigMap{
		Name:      "test-haproxy-config",
		Namespace: hubNamespace,
		Labels:    config.PlatformPrometheusMatchLabels,
		Data:      map[string]string{},
	}

	platformScrapeConfig := &cooprometheusv1alpha1.ScrapeConfig{
		Name:      "test-scrape-config",
		Namespace: hubNamespace,
		Labels:    config.PlatformPrometheusMatchLabels,
	}

	platformRule := &prometheusv1.PrometheusRule{
		Name:      "test-prometheus-rule",
		Namespace: hubNamespace,
		Labels:    config.PlatformPrometheusMatchLabels,
	}

	uwlAgent := &cooprometheusv1alpha1.PrometheusAgent{
		Name:      "test-prometheus-agent-uwl",
		Namespace: hubNamespace,
		Labels:    config.UserWorkloadPrometheusMatchLabels,
		Spec: cooprometheusv1alpha1.PrometheusAgentSpec{
			CommonPrometheusFields: cooprometheusv1.CommonPrometheusFields{
				LogLevel:   "warn",
				ConfigMaps: []string{"test-haproxy-config-uwl"},
				RemoteWrite: []cooprometheusv1.RemoteWriteSpec{
					{
						Name: ptr.To(config.RemoteWriteCfgName),
					},
				},
			},
		},
	}

	uwlHAProxyCM := &corev1.ConfigMap{
		Name:      "test-haproxy-config-uwl",
		Namespace: hubNamespace,
		Labels:    config.UserWorkloadPrometheusMatchLabels,
		Data:      map[string]string{},
	}

	uwlCooRule := &cooprometheusv1.PrometheusRule{
		Name:      "test-uwl-rule-rhobs",
		Namespace: hubNamespace,
		Labels:    config.UserWorkloadPrometheusMatchLabels,
		Spec: cooprometheusv1.PrometheusRuleSpec{
			Groups: []cooprometheusv1.RuleGroup{
				{Name: "uwl-rules", Interval: ptr.To(cooprometheusv1.Duration("30s"))},
			},
		},
	}

	platformManagedClusterAddOn := &addonapiv1beta1.ManagedClusterAddOn{
		Namespace: spokeName,
		Name:      "observability-controller",
		Status: addonapiv1beta1.ManagedClusterAddOnStatus{
			ConfigReferences: []addonapiv1beta1.ConfigReference{
				{
					Group:    "monitoring.rhobs",
					Resource: cooprometheusv1alpha1.PrometheusAgentName,
					DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
						Name:      platformAgent.Name,
						Namespace: platformAgent.Namespace,
					},
				},
				{
					Group:    "",
					Resource: "configmaps",
					DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
						Name:      platformHAProxyCM.Name,
						Namespace: platformHAProxyCM.Namespace,
					},
				},
				{
					Group:    "monitoring.rhobs",
					Resource: cooprometheusv1alpha1.ScrapeConfigName,
					DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
						Name:      platformScrapeConfig.Name,
						Namespace: platformScrapeConfig.Namespace,
					},
				},
				{
					Group:    "monitoring.coreos.com",
					Resource: prometheusv1.PrometheusRuleName,
					DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
						Name:      platformRule.Name,
						Namespace: platformRule.Namespace,
					},
				},
			},
		},
	}

	cmao := &addonapiv1beta1.ClusterManagementAddOn{
		Name: addoncfg.Name,
		UID:  types.UID("test-cmao-uid"),
	}
	require.NoError(t, controllerutil.SetOwnerReference(cmao, platformAgent, scheme))
	require.NoError(t, controllerutil.SetOwnerReference(cmao, uwlAgent, scheme))

	// Alertmanager secrets
	alertmanagerAccessorSecret := &corev1.Secret{
		Name:      config.AlertmanagerAccessorSecretName,
		Namespace: addoncfg.InstallNamespace,
		Data: map[string][]byte{
			"key":  []byte("data"),
			"pass": []byte("data"),
		},
	}

	createResources := func() []client.Object {
		return []client.Object{
			&corev1.Namespace{
				Name: hubNamespace,
			},
			&corev1.Namespace{
				Name: spokeName,
			},
			&clusterv1.ManagedCluster{
				Name: spokeName,
				Labels: map[string]string{
					config.ManagedClusterLabelClusterID: "test-cluster-id",
					clusterinfov1beta1.LabelKubeVendor:  string(clusterinfov1beta1.KubeVendorOpenShift),
					clusterinfov1beta1.OCPVersionMajor:  "5",
				},
			},
			&corev1.ConfigMap{
				Name:      config.ImagesConfigMapObjKey.Name,
				Namespace: config.ImagesConfigMapObjKey.Namespace,
				Data: map[string]string{
					"obo_prometheus_rhel9_operator": "obo-prom-operator-image",
					"kube_rbac_proxy":               "kube-rbac-proxy-image",
					"prometheus_config_reloader":    "prometheus-config-reload-image",
					"kube_state_metrics":            "quay.io/kube/kube-state-metrics",
					"node_exporter":                 "quay.io/kube/node-exporter",
					"prometheus":                    "quay.io/prometheus/prometheus",
					"endpoint_monitoring_operator":  "endpoint-monitoring-operator-image",
				},
			},
			platformAgent.DeepCopy(),
			platformHAProxyCM.DeepCopy(),
			platformScrapeConfig.DeepCopy(),
			platformRule.DeepCopy(),
			uwlAgent.DeepCopy(),
			uwlHAProxyCM.DeepCopy(),
			cmao.DeepCopy(),
			alertmanagerAccessorSecret.DeepCopy(),
			&corev1.Secret{
				Name:      config.ClientCertSecretName,
				Namespace: config.HubInstallNamespace,
				Data: map[string][]byte{
					"tls.crt": []byte("test-crt"),
					"tls.key": []byte("test-key"),
				},
			},
			&corev1.Secret{
				Name:      config.HubCASecretName,
				Namespace: config.HubInstallNamespace,
				Data: map[string][]byte{
					"ca.crt": []byte("test-ca"),
				},
			},
			&corev1.Secret{
				Name:      config.ClientCertSecretName,
				Namespace: hubNamespace,
				Data: map[string][]byte{
					"tls.crt": []byte("test-crt"),
					"tls.key": []byte("test-key"),
				},
			},
			&corev1.Secret{
				Name:      config.HubCASecretName,
				Namespace: hubNamespace,
				Data: map[string][]byte{
					"ca.crt": []byte("test-ca"),
				},
			},
			&configv1.ClusterVersion{
				Name: "version",
				Spec: configv1.ClusterVersionSpec{
					ClusterID: configv1.ClusterID("97e51387-3da1-4ae4-89e3-f29bcd42fd42"),
				},
			},
		}
	}

	testCases := map[string]struct {
		addon                 *addonapiv1beta1.ManagedClusterAddOn
		platformEnabled       bool
		userWorkloadsEnabled  bool
		proxyConfig           *addon.ProxyConfig
		thanosOperatorEnabled bool
		tolerations           []corev1.Toleration
		nodeSelector          map[string]string
		resources             func() []client.Object
		expects               func(t *testing.T, opts Options, err error)
	}{
		"no metrics collection enabled": {
			resources: createResources,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.Equal(t, spokeName, opts.ClusterName)
				assert.Equal(t, clusterID, opts.ClusterID)
				assert.Nil(t, opts.Platform.PrometheusAgent)
				assert.Nil(t, opts.UserWorkloads.PrometheusAgent)
				assert.False(t, opts.IsPlatformEnabled())
				assert.False(t, opts.IsUserWorkloadsEnabled())
			},
		},
		"missing cluster ID": {
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			resources: func() []client.Object {
				res := filterOutResource[*clusterv1.ManagedCluster](createResources(), "")
				res = append(res, &clusterv1.ManagedCluster{
					Name: spokeName,
				})
				return res
			},
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.Equal(t, spokeName, opts.ClusterID) // Cluster ID should be set to the cluster name
			},
		},
		"missing image override": {
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			resources: func() []client.Object {
				res := filterOutResource[*corev1.ConfigMap](createResources(), config.ImagesConfigMapObjKey.Name)
				res = append(res, &corev1.ConfigMap{
					Name:      config.ImagesConfigMapObjKey.Name,
					Namespace: config.ImagesConfigMapObjKey.Namespace,
					Data: map[string]string{ // Missing image overrides for config reloader
						"obo_prometheus_rhel9_operator": "obo_prom-operator-image",
						"kube_rbac_proxy":               "kube-rbac-proxy-image",
					},
				})
				return res
			},
			expects: func(t *testing.T, opts Options, err error) {
				require.Error(t, err)
				assert.ErrorIs(t, err, config.ErrMissingImageOverride)
			},
		},
		"missing config reference": {
			addon: &addonapiv1beta1.ManagedClusterAddOn{
				Namespace: spokeName,
				Name:      "observability-controller",
			},
			platformEnabled: true,
			resources:       createResources,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.False(t, opts.IsPlatformEnabled())
			},
		},

		"platform collection is enabled, coo is not installed": {
			resources: func() []client.Object {
				ret := createResources()
				ret = append(ret, newManifestWork(spokeName))
				return ret
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				// Check that cluster identifiers are set
				assert.Equal(t, "test-cluster-id", opts.ClusterID)
				assert.Equal(t, "test-spoke", opts.ClusterName)
				// Check that image overrides are set
				assert.Equal(t, "obo-prom-operator-image", opts.Images.CooPrometheusOperatorImage)
				assert.Equal(t, "kube-rbac-proxy-image", opts.Images.KubeRBACProxy)
				assert.Equal(t, "prometheus-config-reload-image", opts.Images.PrometheusConfigReloader)
				// Check that the Prometheus agent is set
				assert.NotNil(t, opts.Platform.PrometheusAgent)
				assert.Equal(t, platformAgent.Spec.LogLevel, opts.Platform.PrometheusAgent.Spec.LogLevel)
				assert.Len(t, opts.Platform.PrometheusAgent.Spec.RemoteWrite, 1)
				// Check that relabelling is added to the remote write config
				assert.Equal(t, spokeName, *opts.Platform.PrometheusAgent.Spec.CommonPrometheusFields.RemoteWrite[0].WriteRelabelConfigs[0].Replacement)
				assert.Equal(t, config.ClusterNameMetricLabel, opts.Platform.PrometheusAgent.Spec.CommonPrometheusFields.RemoteWrite[0].WriteRelabelConfigs[0].TargetLabel)
				assert.Len(t, opts.Platform.PrometheusAgent.Spec.CommonPrometheusFields.RemoteWrite[0].WriteRelabelConfigs, 5)
				// Check that the secrets are set
				assert.Len(t, opts.Secrets, 5)
				// Check that user workloads are not enabled
				assert.Nil(t, opts.UserWorkloads.PrometheusAgent)
				// Check that scrape configs are set
				assert.Len(t, opts.Platform.ScrapeConfigs, 1)
				// Check that CoreOS PrometheusRules are included
				assert.Len(t, opts.Platform.Rules, 1, "expected one monitoring.coreos.com PrometheusRule")
				assert.Equal(t, platformRule.Name, opts.Platform.Rules[0].Name, "expected CoreOS PrometheusRule")
				assert.Empty(t, opts.Platform.COORules, "platform should not have COO rules")
				assert.False(t, opts.COOInstalled)
				assert.NotEmpty(t, opts.CRDEstablishedAnnotation)
			},
		},
		"platform collection is enabled, coo is installed": {
			resources: func() []client.Object {
				ret := createResources()
				ret = append(ret, newManifestWork(spokeName))
				for i, obj := range ret {
					if mc, ok := obj.(*clusterv1.ManagedCluster); ok {
						mc.Status.ClusterClaims = []clusterv1.ManagedClusterClaim{
							{Name: addoncfg.CooStatusClaimName, Value: "external"},
						}
						ret[i] = mc
						break
					}
				}
				return ret
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.True(t, opts.COOInstalled)
				assert.Empty(t, opts.CRDEstablishedAnnotation)
			},
		},
		"platform collection is enabled, coo is installed by mcoa": {
			resources: func() []client.Object {
				ret := createResources()
				ret = append(ret, newManifestWork(spokeName))
				for i, obj := range ret {
					if mc, ok := obj.(*clusterv1.ManagedCluster); ok {
						mc.Status.ClusterClaims = []clusterv1.ManagedClusterClaim{
							{Name: addoncfg.CooStatusClaimName, Value: "mcoa"},
						}
						ret[i] = mc
						break
					}
				}
				return ret
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.True(t, opts.COOInstalled)
				assert.Empty(t, opts.CRDEstablishedAnnotation)
			},
		},
		"platform collection is enabled, non-OpenShift cluster, CRDs established": {
			resources: func() []client.Object {
				ret := createResources()
				ret = append(ret, newManifestWork(spokeName))
				for i, obj := range ret {
					if mc, ok := obj.(*clusterv1.ManagedCluster); ok {
						mc.Labels[clusterinfov1beta1.LabelKubeVendor] = "Other"
						delete(mc.Labels, clusterinfov1beta1.OCPVersionMajor)
						ret[i] = mc
						break
					}
				}
				return ret
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.False(t, opts.IsOpenShiftVendor)
				assert.False(t, opts.COOInstalled)
				assert.JSONEq(t, `{"prometheusAgent":"12:00","scrapeConfig":"12:00"}`, opts.CRDEstablishedAnnotation)
			},
		},
		"platform collection is enabled, non-OpenShift cluster, CRDs partially established": {
			resources: func() []client.Object {
				ret := createResources()
				mw := newManifestWork(spokeName)
				// Set ScrapeConfig CRD to not established (False)
				for i, m := range mw.Status.ResourceStatus.Manifests {
					if strings.Contains(m.ResourceMeta.Name, cooprometheusv1alpha1.ScrapeConfigName) {
						for j, v := range m.StatusFeedbacks.Values {
							if v.Name == addoncfg.IsEstablishedFeedbackName {
								mw.Status.ResourceStatus.Manifests[i].StatusFeedbacks.Values[j].Value.String = ptr.To("False")
							}
						}
					}
				}
				ret = append(ret, mw)
				for i, obj := range ret {
					if mc, ok := obj.(*clusterv1.ManagedCluster); ok {
						mc.Labels[clusterinfov1beta1.LabelKubeVendor] = "Other"
						delete(mc.Labels, clusterinfov1beta1.OCPVersionMajor)
						ret[i] = mc
						break
					}
				}
				return ret
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.False(t, opts.IsOpenShiftVendor)
				assert.False(t, opts.COOInstalled)
				assert.Empty(t, opts.CRDEstablishedAnnotation)
			},
		},
		"platform collection is enabled, non-OpenShift cluster, CRDs not established": {
			resources: func() []client.Object {
				ret := createResources()
				for i, obj := range ret {
					if mc, ok := obj.(*clusterv1.ManagedCluster); ok {
						mc.Labels[clusterinfov1beta1.LabelKubeVendor] = "Other"
						delete(mc.Labels, clusterinfov1beta1.OCPVersionMajor)
						ret[i] = mc
						break
					}
				}
				return ret
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.False(t, opts.IsOpenShiftVendor)
				assert.False(t, opts.COOInstalled)
				assert.Empty(t, opts.CRDEstablishedAnnotation)
			},
		},
		"TLS profile values are extracted from feedback": {
			resources: func() []client.Object {
				ret := createResources()
				ret = append(ret, newManifestWork(spokeName))
				return ret
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.Equal(t, "VersionTLS13", opts.TLSMinVersion)
				assert.Equal(t, "TLS_AES_128_GCM_SHA256,TLS_AES_256_GCM_SHA384", opts.TLSCipherSuites)
				assert.Equal(t, "X25519,secp256r1", opts.TLSGroups)
				assert.False(t, opts.HostedMode)
			},
		},
		"TLS profile values are read from hub API in hosted mode": {
			resources: func() []client.Object {
				res := filterOutResource[*clusterv1.ManagedCluster](createResources(), "")
				res = append(res, &clusterv1.ManagedCluster{
					Name: spokeName,
					Labels: map[string]string{
						config.ManagedClusterLabelClusterID: "test-cluster-id",
						clusterinfov1beta1.LabelKubeVendor:  string(clusterinfov1beta1.KubeVendorOpenShift),
						clusterinfov1beta1.OCPVersionMajor:  "5",
					},
					Annotations: map[string]string{
						addoncfg.KlusterletDeployModeAnnotation: addoncfg.KlusterletDeployModeHosted,
					},
				})
				// Add the TLS profile ConfigMap on the hub (not via ManifestWork feedback)
				res = append(res, &corev1.ConfigMap{
					Name:      addoncfg.TLSProfileConfigMapName,
					Namespace: addoncfg.TLSProfileConfigMapNamespace,
					Data: map[string]string{
						addoncfg.TLSMinVersionDataKey:   "VersionTLS13",
						addoncfg.TLSCipherSuitesDataKey: "TLS_AES_128_GCM_SHA256",
					},
				})
				return res
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.True(t, opts.HostedMode)
				assert.True(t, opts.TLSProfileEnabled)
				assert.Equal(t, "VersionTLS13", opts.TLSMinVersion)
				assert.Equal(t, "TLS_AES_128_GCM_SHA256", opts.TLSCipherSuites)
			},
		},
		"TLS profile defaults gracefully in hosted mode when ConfigMap not found": {
			resources: func() []client.Object {
				res := filterOutResource[*clusterv1.ManagedCluster](createResources(), "")
				res = append(res, &clusterv1.ManagedCluster{
					Name: spokeName,
					Labels: map[string]string{
						config.ManagedClusterLabelClusterID: "test-cluster-id",
						clusterinfov1beta1.LabelKubeVendor:  string(clusterinfov1beta1.KubeVendorOpenShift),
						clusterinfov1beta1.OCPVersionMajor:  "5",
					},
					Annotations: map[string]string{
						addoncfg.KlusterletDeployModeAnnotation: addoncfg.KlusterletDeployModeHosted,
					},
				})
				// No TLS profile ConfigMap — should fall back to defaults
				return res
			},
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.True(t, opts.HostedMode)
				assert.True(t, opts.TLSProfileEnabled)
				assert.Empty(t, opts.TLSMinVersion, "should be empty when ConfigMap not found")
				assert.Empty(t, opts.TLSCipherSuites, "should be empty when ConfigMap not found")
			},
		},
		"user workloads collection is enabled": {
			resources: createResources,
			addon: &addonapiv1beta1.ManagedClusterAddOn{
				Namespace: spokeName,
				Name:      "observability-controller",
				Status: addonapiv1beta1.ManagedClusterAddOnStatus{
					ConfigReferences: []addonapiv1beta1.ConfigReference{
						{
							Group:    "monitoring.rhobs",
							Resource: cooprometheusv1alpha1.PrometheusAgentName,
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      uwlAgent.Name,
								Namespace: uwlAgent.Namespace,
							},
						},
						{
							Group:    "",
							Resource: "configmaps",
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      uwlHAProxyCM.Name,
								Namespace: uwlHAProxyCM.Namespace,
							},
						},
					},
				},
			},
			userWorkloadsEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.NotNil(t, opts.UserWorkloads.PrometheusAgent)
				assert.Nil(t, opts.Platform.PrometheusAgent)
				assert.Equal(t, uwlAgent.Spec.LogLevel, opts.UserWorkloads.PrometheusAgent.Spec.LogLevel)
				// Check that relabelling is added to the remote write config
				assert.Equal(t, spokeName, *opts.UserWorkloads.PrometheusAgent.Spec.CommonPrometheusFields.RemoteWrite[0].WriteRelabelConfigs[0].Replacement)
				assert.Equal(t, config.ClusterNameMetricLabel, opts.UserWorkloads.PrometheusAgent.Spec.CommonPrometheusFields.RemoteWrite[0].WriteRelabelConfigs[0].TargetLabel)
				assert.Len(t, opts.UserWorkloads.PrometheusAgent.Spec.CommonPrometheusFields.RemoteWrite[0].WriteRelabelConfigs, 5)
				assert.False(t, opts.COOInstalled)
			},
		},
		"user workloads collection with monitoring.rhobs PrometheusRule (federating from COO)": {
			resources: func() []client.Object {
				return append(createResources(), uwlCooRule.DeepCopy())
			},
			addon: &addonapiv1beta1.ManagedClusterAddOn{
				Namespace: spokeName,
				Name:      "observability-controller",
				Status: addonapiv1beta1.ManagedClusterAddOnStatus{
					ConfigReferences: []addonapiv1beta1.ConfigReference{
						{
							Group:    "monitoring.rhobs",
							Resource: cooprometheusv1alpha1.PrometheusAgentName,
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      uwlAgent.Name,
								Namespace: uwlAgent.Namespace,
							},
						},
						{
							Group:    "",
							Resource: "configmaps",
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      uwlHAProxyCM.Name,
								Namespace: uwlHAProxyCM.Namespace,
							},
						},
						{
							Group:    "monitoring.rhobs",
							Resource: cooprometheusv1.PrometheusRuleName,
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      uwlCooRule.Name,
								Namespace: uwlCooRule.Namespace,
							},
						},
					},
				},
			},
			userWorkloadsEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.NotNil(t, opts.UserWorkloads.PrometheusAgent)
				assert.Nil(t, opts.Platform.PrometheusAgent)
				// When federating UWL metrics from COO, users define PrometheusRules with monitoring.rhobs API; MCOA must include them.
				require.Len(t, opts.UserWorkloads.COORules, 1, "expected one monitoring.rhobs PrometheusRule for UWL")
				assert.Equal(t, uwlCooRule.Name, opts.UserWorkloads.COORules[0].Name, "expected RHOBS UWL PrometheusRule to be loaded")
				assert.False(t, opts.COOInstalled)
			},
		},
		"user workload is enabled and is hypershift hub": {
			addon: &addonapiv1beta1.ManagedClusterAddOn{
				Namespace: spokeName,
				Name:      "observability-controller",
				Status: addonapiv1beta1.ManagedClusterAddOnStatus{
					ConfigReferences: []addonapiv1beta1.ConfigReference{
						{
							Group:    "monitoring.rhobs",
							Resource: cooprometheusv1alpha1.PrometheusAgentName,
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      uwlAgent.Name,
								Namespace: uwlAgent.Namespace,
							},
						},
						{
							Group:    "",
							Resource: "configmaps",
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      uwlHAProxyCM.Name,
								Namespace: uwlHAProxyCM.Namespace,
							},
						},
						{
							Group:    "",
							Resource: "scrapeconfigs",
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      "etcd-base",
								Namespace: hubNamespace,
							},
						},
						{
							Group:    "",
							Resource: "scrapeconfigs",
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      "apiserver-base",
								Namespace: hubNamespace,
							},
						},
						{
							Group:    "",
							Resource: "prometheusrules",
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      "etcd-base",
								Namespace: hubNamespace,
							},
						},
						{
							Group:    "",
							Resource: "prometheusrules",
							DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
								Name:      "apiserver-base",
								Namespace: hubNamespace,
							},
						},
					},
				},
			},
			resources: func() []client.Object {
				res := filterOutResource[*clusterv1.ManagedCluster](createResources(), "")
				res = append(res, &clusterv1.ManagedCluster{
					Name: "local-cluster-custom-name",
					Labels: map[string]string{
						addoncfg.ManagedClusterLabelClusterID:                       "test-cluster-id",
						"feature.open-cluster-management.io/addon-hypershift-addon": "available",
						"local-cluster":                    "true",
						clusterinfov1beta1.LabelKubeVendor: string(clusterinfov1beta1.KubeVendorOpenShift),
					},
				})
				res = append(res, newHCPResources()...)
				res = append(res, newHCPConfigResources(hubNamespace)...)
				return res
			},
			userWorkloadsEnabled: true,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				assert.NotNil(t, opts.UserWorkloads.ServiceMonitors)
				assert.Len(t, opts.UserWorkloads.ServiceMonitors, 2)
				assert.NotNil(t, opts.UserWorkloads.ScrapeConfigs)
				assert.Len(t, opts.UserWorkloads.ScrapeConfigs, 2)
				assert.NotNil(t, opts.UserWorkloads.Rules)
				assert.Len(t, opts.UserWorkloads.Rules, 2)

				var etcdMetrics, apiserverMetrics []string
				for _, sm := range opts.UserWorkloads.ServiceMonitors {
					if sm.Name == config.AcmEtcdServiceMonitorName {
						etcdMetrics = extractMetricsFilterFromServiceMonitor(sm)
					}
					if sm.Name == config.AcmApiServerServiceMonitorName {
						apiserverMetrics = extractMetricsFilterFromServiceMonitor(sm)
					}
				}

				assert.Equal(t, []string{"etcd_metric", "etcd_rule_dependent_metric"}, etcdMetrics)
				assert.Equal(t, []string{"apiserver_metric", "apiserver_rule_dependent_metric"}, apiserverMetrics)

				assert.Len(t, opts.UserWorkloads.PrometheusAgent.Spec.CommonPrometheusFields.RemoteWrite[0].WriteRelabelConfigs, 8)
			},
		},
		"proxy configuration is enabled": {
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			proxyConfig: &addon.ProxyConfig{
				HTTPProxy: func() *url.URL {
					u, _ := url.Parse("http://proxy.example.com:8080")
					return u
				}(),
				NoProxy: "*.example.com",
			},
			tolerations: []corev1.Toleration{
				{
					Key:      "node-role.kubernetes.io/infra",
					Operator: "Exists",
					Effect:   "NoSchedule",
				},
			},
			nodeSelector: map[string]string{"node-role.kubernetes.io/infra": ""},
			resources:    createResources,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				require.NotNil(t, opts.Platform.PrometheusAgent)
				require.NotEmpty(t, opts.Platform.PrometheusAgent.Spec.RemoteWrite)

				expectedProxyURL := "http://proxy.example.com:8080"
				expectedNoProxy := "*.example.com"

				for _, rw := range opts.Platform.PrometheusAgent.Spec.RemoteWrite {
					require.NotNil(t, rw.ProxyURL)
					assert.Equal(t, expectedProxyURL, *rw.ProxyURL)
					require.NotNil(t, rw.NoProxy)
					assert.Equal(t, expectedNoProxy, *rw.NoProxy)
				}

				assert.Equal(t, []corev1.Toleration{
					{
						Key:      "node-role.kubernetes.io/infra",
						Operator: "Exists",
						Effect:   "NoSchedule",
					},
				}, opts.Platform.PrometheusAgent.Spec.Tolerations)
				assert.Equal(t, map[string]string{"node-role.kubernetes.io/infra": ""}, opts.Platform.PrometheusAgent.Spec.NodeSelector)
			},
		},
		"proxy configuration with https proxy and ca bundle": {
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			proxyConfig: &addon.ProxyConfig{
				HTTPSProxy: func() *url.URL {
					u, _ := url.Parse("https://secure-proxy.example.com:8443")
					return u
				}(),
				HTTPProxy: func() *url.URL {
					u, _ := url.Parse("http://proxy.example.com:8080")
					return u
				}(),
				NoProxy:  "*.example.com",
				CABundle: []byte("-----BEGIN CERTIFICATE-----\ntest-proxy-ca\n-----END CERTIFICATE-----"),
			},
			resources: createResources,
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				require.NotNil(t, opts.Platform.PrometheusAgent)
				require.NotEmpty(t, opts.Platform.PrometheusAgent.Spec.RemoteWrite)

				expectedProxyURL := "https://secure-proxy.example.com:8443"
				expectedNoProxy := "*.example.com"

				for _, rw := range opts.Platform.PrometheusAgent.Spec.RemoteWrite {
					require.NotNil(t, rw.ProxyURL)
					assert.Equal(t, expectedProxyURL, *rw.ProxyURL)
					require.NotNil(t, rw.NoProxy)
					assert.Equal(t, expectedNoProxy, *rw.NoProxy)
				}

				// Verify CA bundle was merged into hub-mtls-ca secret
				trimmedID := config.GetTrimmedClusterID(opts.HubClusterID)
				expectedCASecretName := config.GetHubMtlsCASecretName(trimmedID)
				var caSecret *corev1.Secret
				for _, s := range opts.Secrets {
					if s.Name == expectedCASecretName {
						caSecret = s
						break
					}
				}
				require.NotNil(t, caSecret, "hub-mtls-ca secret not found in opts.Secrets")
				caCert := string(caSecret.Data["ca.crt"])
				assert.Contains(t, caCert, "test-ca")
				assert.Contains(t, caCert, "test-proxy-ca")
				assert.Equal(t, "test-ca\n-----BEGIN CERTIFICATE-----\ntest-proxy-ca\n-----END CERTIFICATE-----\n", caCert)
			},
		},
		"proxy configuration routes by remote write target scheme": {
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			proxyConfig: &addon.ProxyConfig{
				HTTPProxy: func() *url.URL {
					u, _ := url.Parse("http://insecure-proxy.example.com:8080")
					return u
				}(),
				HTTPSProxy: func() *url.URL {
					u, _ := url.Parse("https://secure-proxy.example.com:8443")
					return u
				}(),
			},
			resources: func() []client.Object {
				res := createResources()
				for _, obj := range res {
					if agent, ok := obj.(*cooprometheusv1alpha1.PrometheusAgent); ok && agent.Name == "test-prometheus-agent" {
						agent.Spec.RemoteWrite = []cooprometheusv1.RemoteWriteSpec{
							{
								Name: ptr.To(config.RemoteWriteCfgName),
								URL:  "http://remote-write.example.com/api/v1/write",
							},
							{
								Name: ptr.To("secondary-remote-write"),
								URL:  "https://remote-write.example.com/api/v1/write",
							},
						}
					}
				}
				return res
			},
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				require.NotNil(t, opts.Platform.PrometheusAgent)
				require.Len(t, opts.Platform.PrometheusAgent.Spec.RemoteWrite, 2)

				require.NotNil(t, opts.Platform.PrometheusAgent.Spec.RemoteWrite[0].ProxyURL)
				assert.Equal(t, "http://insecure-proxy.example.com:8080", *opts.Platform.PrometheusAgent.Spec.RemoteWrite[0].ProxyURL)

				require.NotNil(t, opts.Platform.PrometheusAgent.Spec.RemoteWrite[1].ProxyURL)
				assert.Equal(t, "https://secure-proxy.example.com:8443", *opts.Platform.PrometheusAgent.Spec.RemoteWrite[1].ProxyURL)
			},
		},
		"thanos operator enabled recomputes proxy configuration for overridden remote-write endpoint": {
			addon:                 platformManagedClusterAddOn,
			platformEnabled:       true,
			thanosOperatorEnabled: true,
			proxyConfig: &addon.ProxyConfig{
				HTTPProxy: func() *url.URL {
					u, _ := url.Parse("http://insecure-proxy.example.com:8080")
					return u
				}(),
				HTTPSProxy: func() *url.URL {
					u, _ := url.Parse("https://secure-proxy.example.com:8443")
					return u
				}(),
				NoProxy: "*.internal.example.com",
			},
			resources: func() []client.Object {
				res := createResources()
				res = append(res, &routev1.Route{
					Name:      mcoaObsAPIRouteName,
					Namespace: config.HubInstallNamespace,
					Spec: routev1.RouteSpec{
						Host: "obs-api.apps.example.com",
					},
				})
				return res
			},
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				require.NotNil(t, opts.Platform.PrometheusAgent)
				require.Len(t, opts.Platform.PrometheusAgent.Spec.RemoteWrite, 1)

				rw := opts.Platform.PrometheusAgent.Spec.RemoteWrite[0]
				assert.Equal(t, cooprometheusv1.URL("https://obs-api.apps.example.com/api/metrics/v1/default/api/v1/receive"), rw.URL)
				require.NotNil(t, rw.ProxyURL)
				// Overridden endpoint is HTTPS, so ProxyURL must recompute to the HTTPS proxy instead of the initial HTTP proxy
				assert.Equal(t, "https://secure-proxy.example.com:8443", *rw.ProxyURL)
				require.NotNil(t, rw.NoProxy)
				assert.Equal(t, "*.internal.example.com", *rw.NoProxy)
			},
		},
		"platform collection is enabled with existing relabel configs": {
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			resources: func() []client.Object {
				res := createResources()
				// Modify the platform agent to include an existing relabel config
				for i, r := range res {
					if pa, ok := r.(*cooprometheusv1alpha1.PrometheusAgent); ok && pa.Name == platformAgent.Name {
						pa.Spec.RemoteWrite = []cooprometheusv1.RemoteWriteSpec{
							{
								Name: ptr.To(config.RemoteWriteCfgName),
								WriteRelabelConfigs: []cooprometheusv1.RelabelConfig{
									{
										SourceLabels: []cooprometheusv1.LabelName{"foo"},
										TargetLabel:  "bar",
										Action:       "replace",
									},
								},
							},
							{
								Name: ptr.To("second-remote-write"),
								WriteRelabelConfigs: []cooprometheusv1.RelabelConfig{
									{
										SourceLabels: []cooprometheusv1.LabelName{"baz"},
										TargetLabel:  "qux",
										Action:       "replace",
									},
								},
							},
						}
						res[i] = pa
						break
					}
				}
				return res
			},
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				require.NotNil(t, opts.Platform.PrometheusAgent)
				require.Len(t, opts.Platform.PrometheusAgent.Spec.RemoteWrite, 2)
				for _, rw := range opts.Platform.PrometheusAgent.Spec.RemoteWrite {
					// There are 5 generated rules + 1 existing
					assert.Len(t, rw.WriteRelabelConfigs, 6)
					if *rw.Name == config.RemoteWriteCfgName {
						// Check that the existing rule is still there
						existingRuleFound := false
						for _, rule := range rw.WriteRelabelConfigs {
							if rule.TargetLabel == "bar" {
								existingRuleFound = true
								break
							}
						}
						assert.True(t, existingRuleFound, "existing relabel config not found")
					}
				}
			},
		},
		"platform collection is enabled with user-defined PrometheusAgent without CMAO owner reference": {
			addon:           platformManagedClusterAddOn,
			platformEnabled: true,
			resources: func() []client.Object {
				res := createResources()
				for i, r := range res {
					if pa, ok := r.(*cooprometheusv1alpha1.PrometheusAgent); ok && pa.Name == platformAgent.Name {
						pa.OwnerReferences = nil
						res[i] = pa
						break
					}
				}
				return res
			},
			expects: func(t *testing.T, opts Options, err error) {
				require.NoError(t, err)
				require.NotNil(t, opts.Platform.PrometheusAgent)
				assert.Equal(t, platformAgent.Spec.LogLevel, opts.Platform.PrometheusAgent.Spec.LogLevel)
			},
		},
	}

	// Run the test cases
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			resources := tc.resources()
			if tc.addon != nil {
				resources = append(resources, tc.addon)
			}
			hubEp, _ := url.Parse("http://remote-write.example.com")
			fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(resources...).Build()
			addonOpts := addon.Options{
				Platform: addon.PlatformOptions{
					Metrics: addon.MetricsOptions{CollectionEnabled: tc.platformEnabled, HubEndpoint: *hubEp},
				},
				UserWorkloads: addon.UserWorkloadOptions{
					Metrics: addon.MetricsOptions{CollectionEnabled: tc.userWorkloadsEnabled},
				},
				ThanosOperatorEnabled: tc.thanosOperatorEnabled,
				Tolerations:           tc.tolerations,
				NodeSelector:          tc.nodeSelector,
			}
			if tc.proxyConfig != nil {
				addonOpts.ProxyConfig = *tc.proxyConfig
			}

			optsBuilder := &OptionsBuilder{
				Client: fakeClient,
			}
			managedClusters := &clusterv1.ManagedClusterList{}
			err := fakeClient.List(context.Background(), managedClusters)
			require.NoError(t, err)
			require.Len(t, managedClusters.Items, 1)
			foundManagedCluster := managedClusters.Items[0]
			opts, err := optsBuilder.Build(context.Background(), tc.addon, &foundManagedCluster, addonOpts)

			tc.expects(t, opts, err)
		})
	}
}

func filterOutResource[T client.Object](resources []client.Object, name string) []client.Object {
	filtered := make([]client.Object, 0, len(resources))

	for _, res := range resources {
		if _, ok := res.(T); ok && (res.GetName() == name || name == "") {
			continue
		}

		filtered = append(filtered, res)
	}

	return filtered
}

func newManifestWork(name string) *workv1.ManifestWork {
	return &workv1.ManifestWork{
		Name:      name,
		Namespace: name,
		Labels: map[string]string{
			addonapiv1beta1.AddonLabelKey: addoncfg.Name,
		},
		Status: workv1.ManifestWorkStatus{
			ResourceStatus: workv1.ManifestResourceStatus{
				Manifests: []workv1.ManifestCondition{
					{
						ResourceMeta: workv1.ManifestResourceMeta{
							Group:    apiextensionsv1.GroupName,
							Resource: "customresourcedefinitions",
							Name:     fmt.Sprintf("%s.%s", cooprometheusv1alpha1.PrometheusAgentName, cooprometheusv1alpha1.SchemeGroupVersion.Group),
						},
						StatusFeedbacks: workv1.StatusFeedbackResult{
							Values: []workv1.FeedbackValue{
								{
									Name: addoncfg.IsEstablishedFeedbackName,
									Value: workv1.FieldValue{
										Type:   workv1.String,
										String: ptr.To("True"),
									},
								},
								{
									Name: addoncfg.LastTransitionTimeFeedbackName,
									Value: workv1.FieldValue{
										Type:   workv1.String,
										String: ptr.To("12:00"),
									},
								},
							},
						},
					},
					{
						ResourceMeta: workv1.ManifestResourceMeta{
							Group:    apiextensionsv1.GroupName,
							Resource: "customresourcedefinitions",
							Name:     fmt.Sprintf("%s.%s", cooprometheusv1alpha1.ScrapeConfigName, cooprometheusv1alpha1.SchemeGroupVersion.Group),
						},
						StatusFeedbacks: workv1.StatusFeedbackResult{
							Values: []workv1.FeedbackValue{
								{
									Name: addoncfg.IsEstablishedFeedbackName,
									Value: workv1.FieldValue{
										Type:   workv1.String,
										String: ptr.To("True"),
									},
								},
								{
									Name: addoncfg.LastTransitionTimeFeedbackName,
									Value: workv1.FieldValue{
										Type:   workv1.String,
										String: ptr.To("12:00"),
									},
								},
							},
						},
					},
					{
						ResourceMeta: workv1.ManifestResourceMeta{
							Group:     "",
							Resource:  "configmaps",
							Name:      addoncfg.TLSProfileConfigMapName,
							Namespace: addoncfg.TLSProfileConfigMapNamespace,
						},
						StatusFeedbacks: workv1.StatusFeedbackResult{
							Values: []workv1.FeedbackValue{
								{
									Name: addoncfg.TLSMinVersionFeedbackName,
									Value: workv1.FieldValue{
										Type:   workv1.String,
										String: ptr.To("VersionTLS13"),
									},
								},
								{
									Name: addoncfg.TLSCipherSuitesFeedbackName,
									Value: workv1.FieldValue{
										Type:   workv1.String,
										String: ptr.To("TLS_AES_128_GCM_SHA256,TLS_AES_256_GCM_SHA384"),
									},
								},
								{
									Name: addoncfg.TLSGroupsFeedbackName,
									Value: workv1.FieldValue{
										Type:   workv1.String,
										String: ptr.To("X25519,secp256r1"),
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func newHCPResources() []client.Object {
	targetPort := intstr.FromString("target")
	return []client.Object{
		&hyperv1.HostedCluster{
			Name:      "name",
			Namespace: "namespace",
			Spec: hyperv1.HostedClusterSpec{
				ClusterID: "cluster-id",
			},
		},
		&prometheusv1.ServiceMonitor{
			Name:      config.HypershiftEtcdServiceMonitorName,
			Namespace: "namespace-name",
			Spec: prometheusv1.ServiceMonitorSpec{
				Endpoints: []prometheusv1.Endpoint{
					{
						Port: "metrics",
					},
				},
			},
		},
		&prometheusv1.ServiceMonitor{
			Name:      config.HypershiftApiServerServiceMonitorName,
			Namespace: "namespace-name",
			Spec: prometheusv1.ServiceMonitorSpec{
				Endpoints: []prometheusv1.Endpoint{
					{
						TargetPort: &targetPort,
						Port:       "client",
					},
				},
			},
		},
	}
}

func newHCPConfigResources(ns string) []client.Object {
	return []client.Object{
		&cooprometheusv1alpha1.ScrapeConfig{
			Name:      "etcd-base",
			Namespace: ns,
			Labels:    config.EtcdHcpUserWorkloadPrometheusMatchLabels,
			Spec: cooprometheusv1alpha1.ScrapeConfigSpec{
				Params: map[string][]string{
					"match[]": {
						`{__name__="etcd_metric"}`,
					},
				},
			},
		},
		&cooprometheusv1alpha1.ScrapeConfig{
			Name:      "apiserver-base",
			Namespace: ns,
			Labels:    config.ApiserverHcpUserWorkloadPrometheusMatchLabels,
			Spec: cooprometheusv1alpha1.ScrapeConfigSpec{
				Params: map[string][]string{
					"match[]": {
						`{__name__="apiserver_metric"}`,
					},
				},
			},
		},
		&prometheusv1.PrometheusRule{
			Name:      "etcd-base",
			Namespace: ns,
			Labels:    config.EtcdHcpUserWorkloadPrometheusMatchLabels,
			Spec: prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Rules: []prometheusv1.Rule{
							{
								Expr: intstr.FromString("sum(etcd_rule_dependent_metric)"),
							},
						},
					},
				},
			},
		},
		&prometheusv1.PrometheusRule{
			Name:      "apiserver-base",
			Namespace: ns,
			Labels:    config.ApiserverHcpUserWorkloadPrometheusMatchLabels,
			Spec: prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Rules: []prometheusv1.Rule{
							{
								Expr: intstr.FromString("apiserver_rule_dependent_metric"),
							},
						},
					},
				},
			},
		},
	}
}

func extractMetricsFilterFromServiceMonitor(sm *prometheusv1.ServiceMonitor) []string {
	for _, relabel := range sm.Spec.Endpoints[0].MetricRelabelConfigs {
		if relabel.Action != "keep" {
			continue
		}

		if relabel.SourceLabels[0] != "__name__" {
			continue
		}

		return strings.Split(strings.Trim(relabel.Regex, "()"), "|")
	}

	return []string{}
}

// TestBuildOptions_HostedTLSHubReadError verifies that Build() propagates non-NotFound
// errors when reading the ocm-tls-profile ConfigMap from the hub API in hosted mode.
func TestBuildOptions_HostedTLSHubReadError(t *testing.T) {
	t.Setenv("UNIT_TEST", "true")
	const (
		hubNamespace = "test-hub-namespace"
		spokeName    = "test-spoke"
	)

	scheme := runtime.NewScheme()
	require.NoError(t, kubescheme.AddToScheme(scheme))
	require.NoError(t, configv1.AddToScheme(scheme))
	require.NoError(t, routev1.AddToScheme(scheme))
	require.NoError(t, cooprometheusv1alpha1.AddToScheme(scheme))
	require.NoError(t, cooprometheusv1.AddToScheme(scheme))
	require.NoError(t, prometheusv1.AddToScheme(scheme))
	require.NoError(t, clusterv1.Install(scheme))
	require.NoError(t, addonapiv1beta1.Install(scheme))
	require.NoError(t, hyperv1.AddToScheme(scheme))
	require.NoError(t, workv1.Install(scheme))

	platformAgent := &cooprometheusv1alpha1.PrometheusAgent{
		Name:      "test-prometheus-agent",
		Namespace: hubNamespace,
		Labels:    config.PlatformPrometheusMatchLabels,
		Spec: cooprometheusv1alpha1.PrometheusAgentSpec{
			CommonPrometheusFields: cooprometheusv1.CommonPrometheusFields{
				RemoteWrite: []cooprometheusv1.RemoteWriteSpec{
					{Name: ptr.To(config.RemoteWriteCfgName)},
				},
				Secrets: []string{config.ClientCertSecretName, config.HubCASecretName},
			},
		},
	}

	cmao := &addonapiv1beta1.ClusterManagementAddOn{
		Name: addoncfg.Name,
		UID:  types.UID("test-cmao-uid"),
	}
	require.NoError(t, controllerutil.SetOwnerReference(cmao, platformAgent, scheme))

	resources := []client.Object{
		&corev1.Namespace{Name: hubNamespace},
		&corev1.Namespace{Name: spokeName},
		&clusterv1.ManagedCluster{
			Name: spokeName,
			Labels: map[string]string{
				config.ManagedClusterLabelClusterID: "test-cluster-id",
				clusterinfov1beta1.LabelKubeVendor:  string(clusterinfov1beta1.KubeVendorOpenShift),
				clusterinfov1beta1.OCPVersionMajor:  "5",
			},
			Annotations: map[string]string{
				addoncfg.KlusterletDeployModeAnnotation: addoncfg.KlusterletDeployModeHosted,
			},
		},
		&corev1.ConfigMap{
			Name:      config.ImagesConfigMapObjKey.Name,
			Namespace: config.ImagesConfigMapObjKey.Namespace,
			Data: map[string]string{
				"obo_prometheus_rhel9_operator": "obo-prom-operator-image",
				"kube_rbac_proxy":               "kube-rbac-proxy-image",
				"prometheus_config_reloader":    "prometheus-config-reload-image",
				"kube_state_metrics":            "quay.io/kube/kube-state-metrics",
				"node_exporter":                 "quay.io/kube/node-exporter",
				"prometheus":                    "quay.io/prometheus/prometheus",
				"endpoint_monitoring_operator":  "endpoint-monitoring-operator-image",
			},
		},
		platformAgent,
		cmao,
		&corev1.Secret{
			Name:      config.AlertmanagerAccessorSecretName,
			Namespace: addoncfg.InstallNamespace,
			Data:      map[string][]byte{"key": []byte("data"), "pass": []byte("data")},
		},
		&corev1.Secret{
			Name:      config.ClientCertSecretName,
			Namespace: config.HubInstallNamespace,
			Data:      map[string][]byte{"tls.crt": []byte("test-crt"), "tls.key": []byte("test-key")},
		},
		&corev1.Secret{
			Name:      config.HubCASecretName,
			Namespace: config.HubInstallNamespace,
			Data:      map[string][]byte{"ca.crt": []byte("test-ca")},
		},
		&corev1.Secret{
			Name:      config.ClientCertSecretName,
			Namespace: hubNamespace,
			Data:      map[string][]byte{"tls.crt": []byte("test-crt"), "tls.key": []byte("test-key")},
		},
		&corev1.Secret{
			Name:      config.HubCASecretName,
			Namespace: hubNamespace,
			Data:      map[string][]byte{"ca.crt": []byte("test-ca")},
		},
		&configv1.ClusterVersion{
			Name: "version",
			Spec: configv1.ClusterVersionSpec{
				ClusterID: configv1.ClusterID("97e51387-3da1-4ae4-89e3-f29bcd42fd42"),
			},
		},
	}

	forbiddenErr := apierrors.NewForbidden(corev1.Resource("configmaps"), addoncfg.TLSProfileConfigMapName, errAccessDenied)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(resources...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if key == (types.NamespacedName{Namespace: addoncfg.TLSProfileConfigMapNamespace, Name: addoncfg.TLSProfileConfigMapName}) {
					return forbiddenErr
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).
		Build()

	optsBuilder := &OptionsBuilder{Client: fakeClient}

	managedClusters := &clusterv1.ManagedClusterList{}
	require.NoError(t, fakeClient.List(context.Background(), managedClusters))
	require.Len(t, managedClusters.Items, 1)

	hubEp, _ := url.Parse("http://remote-write.example.com")
	mcAddon := &addonapiv1beta1.ManagedClusterAddOn{
		Namespace: spokeName,
		Name:      "observability-controller",
		Status: addonapiv1beta1.ManagedClusterAddOnStatus{
			ConfigReferences: []addonapiv1beta1.ConfigReference{
				{
					Group:    "monitoring.rhobs",
					Resource: cooprometheusv1alpha1.PrometheusAgentName,
					DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
						Name:      platformAgent.Name,
						Namespace: platformAgent.Namespace,
					},
				},
			},
		},
	}

	_, err := optsBuilder.Build(context.Background(), mcAddon, &managedClusters.Items[0], addon.Options{
		Platform: addon.PlatformOptions{
			Metrics: addon.MetricsOptions{CollectionEnabled: true, HubEndpoint: *hubEp},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read TLS profile ConfigMap from hub")
}
