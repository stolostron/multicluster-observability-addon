package manifests_test

import (
	"encoding/json"
	"net/url"
	"testing"

	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/handlers"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/manifests"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/validation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestBuildValues(t *testing.T) {
	testCases := map[string]struct {
		Options     handlers.Options
		ExpectError bool
		Expect      func(t *testing.T, values *manifests.MetricsValues)
	}{
		"with platform resources": {
			Options: handlers.Options{
				Platform: handlers.Collector{
					PrometheusAgent: &cooprometheusv1alpha1.PrometheusAgent{
						Spec: cooprometheusv1alpha1.PrometheusAgentSpec{
							CommonPrometheusFields: cooprometheusv1.CommonPrometheusFields{
								LogLevel: "info",
							},
						},
					},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.True(t, values.PlatformEnabled)
				assert.False(t, values.UserWorkloadsEnabled)
				assert.NotEmpty(t, values.Platform.PrometheusAgentSpec)
			},
		},
		"with user workloads resources": {
			Options: handlers.Options{
				UserWorkloads: handlers.Collector{
					PrometheusAgent: &cooprometheusv1alpha1.PrometheusAgent{
						Spec: cooprometheusv1alpha1.PrometheusAgentSpec{
							CommonPrometheusFields: cooprometheusv1.CommonPrometheusFields{
								LogLevel: "info",
							},
						},
					},
					ScrapeConfigs: []*cooprometheusv1alpha1.ScrapeConfig{},
					Rules:         []*prometheusv1.PrometheusRule{},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.False(t, values.PlatformEnabled)
				assert.True(t, values.UserWorkloadsEnabled)
				assert.NotEmpty(t, values.UserWorkload.PrometheusAgentSpec)
			},
		},
		"with TLS groups": {
			Options: handlers.Options{
				IsOpenShiftVendor: true,
				TLSMinVersion:     "VersionTLS12",
				TLSCipherSuites:   "TLS_AES_128_GCM_SHA256",
				TLSGroups:         "X25519,secp256r1,not-a-group",
				Platform: handlers.Collector{
					PrometheusAgent: &cooprometheusv1alpha1.PrometheusAgent{
						Spec: cooprometheusv1alpha1.PrometheusAgentSpec{
							CommonPrometheusFields: cooprometheusv1.CommonPrometheusFields{
								LogLevel: "info",
								Containers: []corev1.Container{
									{Name: "kube-rbac-proxy"},
								},
							},
						},
					},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				// unknown group names are dropped, known ones map to numeric CurveIDs
				assert.Equal(t, "29,23", values.TLSCurvePreferences)

				var agentSpec cooprometheusv1alpha1.PrometheusAgentSpec
				require.NoError(t, json.Unmarshal([]byte(values.Platform.PrometheusAgentSpec.Data), &agentSpec))
				assert.Contains(t, agentSpec.Containers[0].Args, "--tls-min-version=VersionTLS12")
				assert.Contains(t, agentSpec.Containers[0].Args, "--tls-cipher-suites=TLS_AES_128_GCM_SHA256")
				assert.Contains(t, agentSpec.Containers[0].Args, "--tls-curve-preferences=29,23")
			},
		},
		"image overrides": {
			Options: handlers.Options{
				Images: config.ImageOverrides{
					CooPrometheusOperatorImage: "obo-prometheus-operator:latest",
					PrometheusConfigReloader:   "prometheus-config-reloader:latest",
					EndpointMonitoringOperator: "endpoint-monitoring-operator:latest",
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, "obo-prometheus-operator:latest", values.Images.CooPrometheusOperator)
				assert.Equal(t, "prometheus-config-reloader:latest", values.Images.PrometheusConfigReloader)
				assert.Equal(t, "endpoint-monitoring-operator:latest", values.Images.EndpointMonitoringOperator)
			},
		},
		"with secrets": {
			Options: handlers.Options{
				Secrets: []*corev1.Secret{
					newSecret("a"),
					newSecret("b"),
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.Secrets, 2)
				assert.Equal(t, "a", values.Secrets[0].Name)
				assert.Equal(t, "b", values.Secrets[1].Name)
			},
		},
		"with configmaps": {
			Options: handlers.Options{
				ConfigMaps: []*corev1.ConfigMap{
					newConfigmap("a"),
					newConfigmap("b"),
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.ConfigMaps, 2)
				assert.Equal(t, "a", values.ConfigMaps[0].Name)
				assert.Equal(t, "b", values.ConfigMaps[1].Name)
			},
		},
		"with platform scrape configs": {
			Options: handlers.Options{
				Platform: handlers.Collector{
					ScrapeConfigs: []*cooprometheusv1alpha1.ScrapeConfig{
						newScrapeConfig("a"),
						newScrapeConfig("b"),
					},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.Platform.ScrapeConfigs, 2)
				assert.Equal(t, "a", values.Platform.ScrapeConfigs[0].Name)
				assert.Equal(t, "raw", values.Platform.ScrapeConfigs[0].Annotations["observability.open-cluster-management.io/resolution-strategy"])
				assert.Equal(t, "b", values.Platform.ScrapeConfigs[1].Name)
			},
		},
		"with user workload scrape configs": {
			Options: handlers.Options{
				UserWorkloads: handlers.Collector{
					ScrapeConfigs: []*cooprometheusv1alpha1.ScrapeConfig{
						newScrapeConfig("a"),
						newScrapeConfig("b"),
					},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.UserWorkload.ScrapeConfigs, 2)
				assert.Equal(t, "a", values.UserWorkload.ScrapeConfigs[0].Name)
				assert.Equal(t, "raw", values.UserWorkload.ScrapeConfigs[0].Annotations["observability.open-cluster-management.io/resolution-strategy"])
				assert.Equal(t, "b", values.UserWorkload.ScrapeConfigs[1].Name)
			},
		},
		"with platform rules": {
			Options: handlers.Options{
				Platform: handlers.Collector{
					Rules: []*prometheusv1.PrometheusRule{newRule("a"), newRule("b")},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.Platform.Rules, 2)
				assert.Equal(t, "a", values.Platform.Rules[0].Name)
				assert.Equal(t, "monitoring.coreos.com/v1", values.Platform.Rules[0].APIVersion)
				assert.Equal(t, "b", values.Platform.Rules[1].Name)
				assert.Equal(t, "monitoring.coreos.com/v1", values.Platform.Rules[1].APIVersion)
			},
		},
		"with user workload rules": {
			Options: handlers.Options{
				UserWorkloads: handlers.Collector{
					Rules: []*prometheusv1.PrometheusRule{newRule("a"), newRule("b")},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.UserWorkload.Rules, 2)
				assert.Equal(t, "a", values.UserWorkload.Rules[0].Name)
				assert.Equal(t, "monitoring.coreos.com/v1", values.UserWorkload.Rules[0].APIVersion)
				assert.Equal(t, "b", values.UserWorkload.Rules[1].Name)
				assert.Equal(t, "monitoring.coreos.com/v1", values.UserWorkload.Rules[1].APIVersion)
			},
		},
		"with user workload COO rules": {
			Options: handlers.Options{
				UserWorkloads: handlers.Collector{
					COORules: []*cooprometheusv1.PrometheusRule{newCOORule("coo-a"), newCOORule("coo-b")},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.UserWorkload.Rules, 2)
				assert.Equal(t, "coo-a", values.UserWorkload.Rules[0].Name)
				assert.Equal(t, "coo-b", values.UserWorkload.Rules[1].Name)
				assert.Equal(t, "monitoring.rhobs/v1", values.UserWorkload.Rules[0].APIVersion)
				assert.Equal(t, "monitoring.rhobs/v1", values.UserWorkload.Rules[1].APIVersion)
			},
		},
		"with mixed user workload rules and COO rules": {
			Options: handlers.Options{
				UserWorkloads: handlers.Collector{
					Rules:    []*prometheusv1.PrometheusRule{newRule("coreos-a")},
					COORules: []*cooprometheusv1.PrometheusRule{newCOORule("rhobs-a")},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.UserWorkload.Rules, 2)
				assert.Equal(t, "coreos-a", values.UserWorkload.Rules[0].Name)
				assert.Equal(t, "monitoring.coreos.com/v1", values.UserWorkload.Rules[0].APIVersion)
				assert.Equal(t, "rhobs-a", values.UserWorkload.Rules[1].Name)
				assert.Equal(t, "monitoring.rhobs/v1", values.UserWorkload.Rules[1].APIVersion)
			},
		},
		"with rule guardrails": {
			Options: handlers.Options{
				Platform: handlers.Collector{
					Rules: []*prometheusv1.PrometheusRule{
						newGuardedRule("user", nil),
						newGuardedRule("mco-default", []metav1.OwnerReference{{Kind: "MultiClusterObservability", Name: "observability", Controller: ptr.To(true)}}),
					},
				},
				UserWorkloads: handlers.Collector{
					COORules: []*cooprometheusv1.PrometheusRule{{
						Name: "coo-user",
						Spec: cooprometheusv1.PrometheusRuleSpec{Groups: []cooprometheusv1.RuleGroup{{
							Name:     "g",
							Interval: ptr.To(cooprometheusv1.Duration("5s")),
						}}},
					}},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				require.Len(t, values.Platform.Rules, 2)

				var user prometheusv1.PrometheusRuleSpec
				require.NoError(t, json.Unmarshal([]byte(values.Platform.Rules[0].Data), &user))
				assert.Equal(t, prometheusv1.Duration("30s"), *user.Groups[0].Interval, "user rule interval is clamped")
				assert.Equal(t, validation.MaxRuleGroupLimit, *user.Groups[0].Limit, "user rule limit is capped")

				var mco prometheusv1.PrometheusRuleSpec
				require.NoError(t, json.Unmarshal([]byte(values.Platform.Rules[1].Data), &mco))
				assert.Equal(t, prometheusv1.Duration("10s"), *mco.Groups[0].Interval, "MCO defaults are deployed as-is")
				assert.Nil(t, mco.Groups[0].Limit)

				require.Len(t, values.UserWorkload.Rules, 1)
				var coo cooprometheusv1.PrometheusRuleSpec
				require.NoError(t, json.Unmarshal([]byte(values.UserWorkload.Rules[0].Data), &coo))
				assert.Equal(t, cooprometheusv1.Duration("30s"), *coo.Groups[0].Interval)
				assert.Equal(t, validation.MaxRuleGroupLimit, *coo.Groups[0].Limit)
			},
		},
		"with user workload service monitors": {
			Options: handlers.Options{
				UserWorkloads: handlers.Collector{
					ServiceMonitors: []*prometheusv1.ServiceMonitor{newServiceMonitor("a"), newServiceMonitor("b")},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Len(t, values.UserWorkload.ServiceMonitors, 2)
				assert.Equal(t, "a", values.UserWorkload.ServiceMonitors[0].Name)
				assert.Equal(t, "b", values.UserWorkload.ServiceMonitors[1].Name)
			},
		},
		"with deploy non ocp stack": {
			Options: handlers.Options{
				Platform: handlers.Collector{
					PrometheusAgent: &cooprometheusv1alpha1.PrometheusAgent{},
				},
				IsOpenShiftVendor: false,
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.True(t, values.DeployNonOCPStack)
				assert.False(t, values.IsOpenShiftVendor)
			},
		},
		"with is openshift vendor true": {
			Options: handlers.Options{
				IsOpenShiftVendor: true,
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.True(t, values.IsOpenShiftVendor)
				assert.False(t, values.DeployNonOCPStack)
			},
		},
		"with is openshift vendor false without metrics": {
			// Simulates a non-OCP cluster with metrics disabled (e.g., when Right-Sizing is enabled).
			// DeployNonOCPStack must be false because no Prometheus stack is deployed,
			// but IsOpenShiftVendor must accurately reflect false so endpoint-monitoring-operator
			// does not inject OpenShift-only resources like kube-rbac-proxy or service-ca TLS secrets.
			Options: handlers.Options{
				IsOpenShiftVendor: false,
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.False(t, values.IsOpenShiftVendor)
				assert.False(t, values.DeployNonOCPStack)
			},
		},
		"with deploy coo resources": {
			Options: handlers.Options{
				Platform: handlers.Collector{
					PrometheusAgent: &cooprometheusv1alpha1.PrometheusAgent{},
				},
				IsHub:        false,
				COOInstalled: false,
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.True(t, values.DeployCOOResources)
			},
		},
		"with prometheus operator annotation": {
			Options: handlers.Options{
				CRDEstablishedAnnotation: "true",
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, "true", values.PrometheusOperatorAnnotations)
			},
		},
		"with hub cluster id": {
			Options: handlers.Options{
				HubClusterID: "12345-67890-abcdef",
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				trimmedID := config.GetTrimmedClusterID("12345-67890-abcdef")
				assert.Equal(t, config.GetHubMtlsCASecretName(trimmedID), values.AlertmanagerRouterCASecretName)
				assert.Equal(t, config.GetHubMtlsCertSecretName(trimmedID), values.ClientCertSecretName)
				assert.Equal(t, config.GetAlertmanagerAccessorSecretName(trimmedID), values.AlertmanagerAccessorSecretName)
			},
		},
		"with cluster name": {
			Options: handlers.Options{
				ClusterName: "test-cluster-name",
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, "test-cluster-name", values.ClusterName)
			},
		},
		"with node exporter options": {
			Options: handlers.Options{
				NodeExporter: addon.NodeExporterOptions{
					HostPort:     19100,
					InternalPort: 19101,
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, int32(19100), values.NodeExporter.HostPort)
				assert.Equal(t, int32(19101), values.NodeExporter.InternalPort)
			},
		},
		"with alertmanager proxy configured (https target)": {
			Options: handlers.Options{
				HubEndpoint: "observatorium.example.com",
				ProxyConfig: addon.ProxyConfig{
					HTTPSProxy: func() *url.URL {
						u, _ := url.Parse("https://secure-proxy.example.com:8443")
						return u
					}(),
					HTTPProxy: func() *url.URL {
						u, _ := url.Parse("http://proxy.example.com:8080")
						return u
					}(),
					NoProxy: "localhost,127.0.0.1",
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, "https://secure-proxy.example.com:8443", values.AlertmanagerProxyURL)
				assert.Equal(t, "localhost,127.0.0.1", values.AlertmanagerNoProxy)
			},
		},
		"with alertmanager proxy fallback to http proxy": {
			Options: handlers.Options{
				HubEndpoint: "observatorium.example.com",
				ProxyConfig: addon.ProxyConfig{
					HTTPProxy: func() *url.URL {
						u, _ := url.Parse("http://proxy.example.com:8080")
						return u
					}(),
					NoProxy: "*.example.com",
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, "http://proxy.example.com:8080", values.AlertmanagerProxyURL)
				assert.Equal(t, "*.example.com", values.AlertmanagerNoProxy)
			},
		},
		"without hub endpoint or proxy config": {
			Options: handlers.Options{},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Empty(t, values.AlertmanagerProxyURL)
				assert.Empty(t, values.AlertmanagerNoProxy)
			},
		},
		"network policy egress ports - default": {
			Options: handlers.Options{
				HubEndpoint: "observatorium.example.com",
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, []int32{443, 6443}, values.NetworkPolicy.EndpointOpEgressPorts)
				assert.Equal(t, []int32{443, 6443}, values.NetworkPolicy.PlatformAgentEgressPorts)
			},
		},
		"network policy egress ports - custom hub port and proxy": {
			Options: handlers.Options{
				HubEndpoint: "hub:8443",
				ProxyConfig: addon.ProxyConfig{
					HTTPSProxy: func() *url.URL {
						u, err := url.Parse("https://proxy:3128")
						require.NoError(t, err)
						return u
					}(),
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, []int32{443, 3128, 6443, 8443}, values.NetworkPolicy.EndpointOpEgressPorts)
			},
		},
		"network policy egress ports - custom remote write ports": {
			Options: handlers.Options{
				Platform: handlers.Collector{
					PrometheusAgent: &cooprometheusv1alpha1.PrometheusAgent{
						Spec: cooprometheusv1alpha1.PrometheusAgentSpec{
							RemoteWrite: []cooprometheusv1.RemoteWriteSpec{
								{
									URL: "https://custom-hub:9443/api/v1/write",
									ProxyURL: func() *string {
										s := "http://corporate-proxy:8080"
										return &s
									}(),
								},
								{
									URL: "http://plain-http-receiver/api/v1/write",
								},
								{
									URL: "https://k8s-api-port-hub:6443/api/v1/write",
								},
							},
						},
					},
				},
			},
			Expect: func(t *testing.T, values *manifests.MetricsValues) {
				assert.Equal(t, []int32{80, 443, 6443, 8080, 9443}, values.NetworkPolicy.PlatformAgentEgressPorts)
			},
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			values, err := manifests.BuildValues(tc.Options)
			if tc.ExpectError {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			tc.Expect(t, values)
		})
	}
}

func newSecret(name string) *corev1.Secret {
	return &corev1.Secret{
		Name: name,
	}
}

func newConfigmap(name string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		Name: name,
	}
}

func newScrapeConfig(name string) *cooprometheusv1alpha1.ScrapeConfig {
	return &cooprometheusv1alpha1.ScrapeConfig{
		Name: name,
		Annotations: map[string]string{
			"observability.open-cluster-management.io/resolution-strategy": "raw",
		},
	}
}

func newRule(name string) *prometheusv1.PrometheusRule {
	return &prometheusv1.PrometheusRule{
		APIVersion: "monitoring.coreos.com/v1",
		Name:       name,
	}
}

func newGuardedRule(name string, owners []metav1.OwnerReference) *prometheusv1.PrometheusRule {
	return &prometheusv1.PrometheusRule{
		APIVersion:      "monitoring.coreos.com/v1",
		Name:            name,
		OwnerReferences: owners,
		Spec: prometheusv1.PrometheusRuleSpec{Groups: []prometheusv1.RuleGroup{{
			Name:     "g",
			Interval: ptr.To(prometheusv1.Duration("10s")),
		}}},
	}
}

func newCOORule(name string) *cooprometheusv1.PrometheusRule {
	return &cooprometheusv1.PrometheusRule{
		Name: name,
	}
}

func newServiceMonitor(name string) *prometheusv1.ServiceMonitor {
	return &prometheusv1.ServiceMonitor{
		Name: name,
	}
}
