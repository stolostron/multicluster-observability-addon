package manifests

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/handlers"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/validation"
	"github.com/stolostron/multicluster-observability-addon/pkg/util"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
)

type MetricsValues struct {
	PlatformEnabled                bool          `json:"platformEnabled"`
	UserWorkloadsEnabled           bool          `json:"userWorkloadsEnabled"`
	Secrets                        []ConfigValue `json:"secrets"`
	ConfigMaps                     []ConfigValue `json:"configMaps"`
	Images                         ImagesValues  `json:"images"`
	PrometheusControllerID         string        `json:"prometheusControllerID"`
	PrometheusCAConfigMapName      string        `json:"prometheusCAConfigMapName"`
	PrometheusServerName           string        `json:"prometheusServerName"`
	AlertmanagerRouterCASecretName string        `json:"alertmanagerRouterCASecretName"`
	AlertmanagerAccessorSecretName string        `json:"alertmanagerAccessorSecretName"`
	ClientCertSecretName           string        `json:"clientCertSecretName"`
	HubClusterID                   string        `json:"hubClusterID"`
	ClusterID                      string        `json:"clusterID"`
	ClusterName                    string        `json:"clusterName"`
	PlatformAlertsEnabled          bool          `json:"platformAlertsEnabled"`
	UserWorkloadAlertsEnabled      bool          `json:"userWorkloadAlertsEnabled"`
	Platform                       Collector     `json:"platform"`
	UserWorkload                   Collector     `json:"userWorkload"`
	DeployNonOCPStack              bool          `json:"deployNonOCPStack"`
	DeployCOOResources             bool          `json:"deployCOOResources"`
	// IsOpenShiftVendor explicitly tracks whether the target cluster is an OpenShift cluster.
	// This is decoupled from DeployNonOCPStack because DeployNonOCPStack is only true when
	// metrics collection is enabled, whereas endpoint-monitoring-operator may still be deployed
	// on non-OCP clusters even with metrics disabled (e.g., when Right-Sizing is enabled).
	IsOpenShiftVendor             bool                              `json:"isOpenShiftVendor"`
	IsHub                         bool                              `json:"isHub"`
	PrometheusOperatorAnnotations string                            `json:"prometheusOperatorAnnotations,omitempty"`
	HubEndpoint                   string                            `json:"hubEndpoint,omitempty"`
	Tolerations                   []corev1.Toleration               `json:"tolerations"`
	NodeSelector                  map[string]string                 `json:"nodeSelector"`
	NodeExporter                  NodeExporterValues                `json:"nodeExporter"`
	ThanosOperator                ThanosOperatorValues              `json:"thanosOperator"`
	HostedMode                    bool                              `json:"hostedMode"`
	TLSProfileEnabled             bool                              `json:"tlsProfileEnabled"`
	TLSMinVersion                 string                            `json:"tlsMinVersion,omitempty"`
	TLSCipherSuites               string                            `json:"tlsCipherSuites,omitempty"`
	TLSCurvePreferences           string                            `json:"tlsCurvePreferences,omitempty"`
	MonitoringStackPatches        []MonitoringStackPatchValues      `json:"monitoringStackPatches"`
	PrometheusServerRemoteWrite   []cooprometheusv1.RemoteWriteSpec `json:"prometheusServerRemoteWrite,omitempty"`
	AlertmanagerProxyURL          string                            `json:"alertmanagerProxyURL,omitempty"`
	AlertmanagerNoProxy           string                            `json:"alertmanagerNoProxy,omitempty"`
	NetworkPolicy                 NetworkPolicyValues               `json:"networkPolicy"`
}

type NetworkPolicyValues struct {
	PlatformAgentEgressPorts []int32 `json:"platformAgentEgressPorts,omitempty"`
	EndpointOpEgressPorts    []int32 `json:"endpointOpEgressPorts,omitempty"`
}

type MonitoringStackPatchValues struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Data      string `json:"data"`
}

// ThanosOperatorValues holds the Thanos operator deployment values for Helm rendering.
// Thanos CRs (ThanosStore, etc.) are built programmatically in the thanos package
// and injected via the wrapper — they do not flow through Helm values.
type ThanosOperatorValues struct {
	Enabled   bool   `json:"enabled"`
	IsHub     bool   `json:"isHub"`
	AppName   string `json:"appName"`
	Component string `json:"component"`
	Image     string `json:"image"`
}

type NodeExporterValues struct {
	HostPort     int32 `json:"hostPort,omitempty"`
	InternalPort int32 `json:"internalPort,omitempty"`
}

type Collector struct {
	AppName             string        `json:"appName"`
	PrometheusAgentSpec ConfigValue   `json:"prometheusAgent"`
	ScrapeConfigs       []ConfigValue `json:"scrapeConfigs"`
	Rules               []ConfigValue `json:"rules"`
	ServiceMonitors     []ConfigValue `json:"serviceMonitors"` // For HCPs custom user workload serviceMonitors
	RBACProxyTLSSecret  string        `json:"rbacProxyTlsSecret"`
	RBACProxyPort       string        `json:"rbacProxyPort"`
}

type ImagesValues struct {
	CooPrometheusOperator      string `json:"cooPrometheusOperator"`
	PrometheusConfigReloader   string `json:"prometheusConfigReloader"`
	KubeStateMetrics           string `json:"kubeStateMetrics"`
	NodeExporter               string `json:"nodeExporter"`
	RBACProxyImage             string `json:"rbacProxyImage"`
	Prometheus                 string `json:"prometheus"`
	EndpointMonitoringOperator string `json:"endpointMonitoringOperator"`
	ThanosOperator             string `json:"thanosOperator"`
}

type ConfigValue struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	Data        string            `json:"data"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	APIVersion  string            `json:"apiVersion,omitempty"`
}

func BuildValues(opts handlers.Options) (*MetricsValues, error) {
	// Convert the IANA group names from the tlsGroups feedback to numeric
	// CurveIDs once, so the Helm value and the injected kube-rbac-proxy args
	// cannot diverge.
	curvePreferences := util.TLSGroupsToCurvePreferences(opts.TLSGroups)

	ret := &MetricsValues{
		PrometheusControllerID:         config.PrometheusControllerID,
		PrometheusCAConfigMapName:      config.PrometheusCAConfigMapName,
		PrometheusServerName:           config.PrometheusServerName,
		AlertmanagerRouterCASecretName: config.GetHubMtlsCASecretName(config.GetTrimmedClusterID(opts.HubClusterID)),
		AlertmanagerAccessorSecretName: config.GetAlertmanagerAccessorSecretName(config.GetTrimmedClusterID(opts.HubClusterID)),
		ClientCertSecretName:           config.GetHubMtlsCertSecretName(config.GetTrimmedClusterID(opts.HubClusterID)),
		HubClusterID:                   opts.HubClusterID,
		ClusterID:                      opts.ClusterID,
		ClusterName:                    opts.ClusterName,
		PlatformAlertsEnabled:          opts.PlatformAlertsEnabled,
		UserWorkloadAlertsEnabled:      opts.UserWorkloadAlertsEnabled,
		Platform: Collector{
			AppName:            config.PlatformMetricsCollectorApp,
			RBACProxyTLSSecret: config.PlatformRBACProxyTLSSecret,
			RBACProxyPort:      strconv.Itoa(config.RBACProxyPort),
		},
		UserWorkload: Collector{
			AppName:            config.UserWorkloadMetricsCollectorApp,
			RBACProxyTLSSecret: config.UserWorkloadRBACProxyTLSSecret,
			RBACProxyPort:      strconv.Itoa(config.RBACProxyPort),
		},
		HubEndpoint:  opts.HubEndpoint,
		NodeSelector: opts.NodeSelector,
		Tolerations:  opts.Tolerations,
		IsHub:        opts.IsHub,
		NodeExporter: NodeExporterValues{
			HostPort:     opts.NodeExporter.HostPort,
			InternalPort: opts.NodeExporter.InternalPort,
		},
		HostedMode:          opts.HostedMode,
		TLSProfileEnabled:   opts.TLSProfileEnabled,
		TLSMinVersion:       opts.TLSMinVersion,
		TLSCipherSuites:     opts.TLSCipherSuites,
		TLSCurvePreferences: curvePreferences,
	}

	if opts.HubEndpoint != "" {
		if proxyURL := opts.ProxyConfig.ProxyURLForTarget("https://" + opts.HubEndpoint); proxyURL != nil {
			ret.AlertmanagerProxyURL = proxyURL.String()
			ret.AlertmanagerNoProxy = opts.ProxyConfig.NoProxy
		}
	}

	if opts.IsOpenShiftVendor {
		configureAgentForOCP(opts.Platform.PrometheusAgent)
		configureAgentForOCP(opts.UserWorkloads.PrometheusAgent)
	} else {
		configureAgentForNonOCP(opts.Platform.PrometheusAgent)
		configureAgentForNonOCP(opts.UserWorkloads.PrometheusAgent)
	}

	configureKubeRBACProxyTLS(opts.Platform.PrometheusAgent, opts.TLSMinVersion, opts.TLSCipherSuites, curvePreferences)
	configureKubeRBACProxyTLS(opts.UserWorkloads.PrometheusAgent, opts.TLSMinVersion, opts.TLSCipherSuites, curvePreferences)

	// Build Prometheus Agent Spec for Platform
	if opts.IsPlatformEnabled() {
		agentJson, err := json.Marshal(opts.Platform.PrometheusAgent.Spec)
		if err != nil {
			return ret, err
		}

		ret.Platform.PrometheusAgentSpec = ConfigValue{
			Data:   string(agentJson),
			Labels: opts.Platform.PrometheusAgent.Labels,
		}
	}

	// Build Prometheus Agent Spec for User Workloads
	if opts.IsUserWorkloadsEnabled() {
		agentJson, err := json.Marshal(opts.UserWorkloads.PrometheusAgent.Spec)
		if err != nil {
			return ret, err
		}

		ret.UserWorkload.PrometheusAgentSpec = ConfigValue{
			Data:   string(agentJson),
			Labels: opts.UserWorkloads.PrometheusAgent.Labels,
		}
	}

	// Build scrape configs
	for _, scrapeConfig := range opts.Platform.ScrapeConfigs {
		target := config.ScrapeClassPlatformTarget
		scheme := "HTTPS"
		scrapeClassName := config.ScrapeClassCfgName
		if !opts.IsOpenShiftVendor {
			target = fmt.Sprintf("%s.%s.svc:9091", config.PrometheusServerName, opts.InstallNamespace)
			scrapeClassName = config.NonOCPScrapeClassName
			scrapeConfig.Spec.TLSConfig = &cooprometheusv1.SafeTLSConfig{
				InsecureSkipVerify: ptr.To(true),
			}
		}

		scrapeConfig.Spec.ScrapeClassName = ptr.To(scrapeClassName)
		scrapeConfig.Spec.Scheme = ptr.To(cooprometheusv1.Scheme(scheme))
		scrapeConfig.Spec.StaticConfigs = []cooprometheusv1alpha1.StaticConfig{
			{
				Targets: []cooprometheusv1alpha1.Target{
					cooprometheusv1alpha1.Target(target),
				},
			},
		}

		scrapeConfigJson, err := json.Marshal(scrapeConfig.Spec)
		if err != nil {
			return ret, err
		}

		ret.Platform.ScrapeConfigs = append(ret.Platform.ScrapeConfigs, ConfigValue{
			Name:        scrapeConfig.Name,
			Data:        string(scrapeConfigJson),
			Labels:      scrapeConfig.Labels,
			Annotations: scrapeConfig.Annotations,
		})
	}

	for _, scrapeConfig := range opts.UserWorkloads.ScrapeConfigs {
		if len(scrapeConfig.Spec.StaticConfigs) == 0 && opts.IsOpenShiftVendor {
			scrapeConfig.Spec.ScrapeClassName = ptr.To(config.ScrapeClassCfgName)
			scrapeConfig.Spec.Scheme = ptr.To(cooprometheusv1.Scheme("HTTPS"))
			scrapeConfig.Spec.StaticConfigs = []cooprometheusv1alpha1.StaticConfig{
				{
					Targets: []cooprometheusv1alpha1.Target{
						cooprometheusv1alpha1.Target(config.ScrapeClassUWLTarget),
					},
				},
			}
		}

		scrapeConfigJson, err := json.Marshal(scrapeConfig.Spec)
		if err != nil {
			return ret, err
		}

		ret.UserWorkload.ScrapeConfigs = append(ret.UserWorkload.ScrapeConfigs, ConfigValue{
			Name:        scrapeConfig.Name,
			Data:        string(scrapeConfigJson),
			Labels:      scrapeConfig.Labels,
			Annotations: scrapeConfig.Annotations,
		})
	}

	// Build rules
	for _, rule := range opts.Platform.Rules {
		ruleJson, err := json.Marshal(guardedRuleSpec(rule))
		if err != nil {
			return ret, err
		}

		ret.Platform.Rules = append(ret.Platform.Rules, ConfigValue{
			Name:       rule.Name,
			Data:       string(ruleJson),
			Labels:     rule.Labels,
			APIVersion: rule.APIVersion,
		})
	}

	for _, rule := range opts.UserWorkloads.Rules {
		ruleJson, err := json.Marshal(guardedRuleSpec(rule))
		if err != nil {
			return ret, err
		}

		configValueItem := ConfigValue{
			Name:       rule.Name,
			Data:       string(ruleJson),
			Labels:     rule.Labels,
			APIVersion: rule.APIVersion,
		}
		targetNamespace := rule.Annotations[config.TargetNamespaceAnnotation]
		if targetNamespace != "" {
			configValueItem.Namespace = targetNamespace
		}
		ret.UserWorkload.Rules = append(ret.UserWorkload.Rules, configValueItem)
	}

	for _, rule := range opts.UserWorkloads.COORules {
		ruleJson, err := json.Marshal(guardedCOORuleSpec(rule))
		if err != nil {
			return ret, err
		}

		configValueItem := ConfigValue{
			Name:       rule.Name,
			Data:       string(ruleJson),
			Labels:     rule.Labels,
			APIVersion: cooprometheusv1.SchemeGroupVersion.Identifier(),
		}
		targetNamespace := rule.Annotations[config.TargetNamespaceAnnotation]
		if targetNamespace != "" {
			configValueItem.Namespace = targetNamespace
		}
		ret.UserWorkload.Rules = append(ret.UserWorkload.Rules, configValueItem)
	}

	// Build HCP's serviceMonitors for userWorkloads
	for _, sm := range opts.UserWorkloads.ServiceMonitors {
		specJson, err := json.Marshal(sm.Spec)
		if err != nil {
			return ret, err
		}

		ret.UserWorkload.ServiceMonitors = append(ret.UserWorkload.ServiceMonitors, ConfigValue{
			Name:      sm.Name,
			Namespace: sm.Namespace,
			Labels:    sm.Labels,
			Data:      string(specJson),
		})
	}

	// Build secrets and config maps
	var err error
	ret.Secrets, err = buildSecrets(opts.Secrets)
	if err != nil {
		return ret, err
	}

	ret.ConfigMaps, err = buildConfigMaps(opts.ConfigMaps)
	if err != nil {
		return ret, err
	}

	ret.PlatformEnabled = opts.IsPlatformEnabled()
	ret.UserWorkloadsEnabled = opts.IsUserWorkloadsEnabled()
	ret.DeployNonOCPStack = !opts.IsOpenShiftVendor && (ret.PlatformEnabled || ret.UserWorkloadsEnabled)
	ret.DeployCOOResources = (ret.PlatformEnabled || ret.UserWorkloadsEnabled) && !opts.COOInstalled
	ret.IsOpenShiftVendor = opts.IsOpenShiftVendor
	ret.PrometheusOperatorAnnotations = opts.CRDEstablishedAnnotation

	// Set images
	ret.Images = ImagesValues{
		CooPrometheusOperator:      opts.Images.CooPrometheusOperatorImage,
		PrometheusConfigReloader:   opts.Images.PrometheusConfigReloader,
		KubeStateMetrics:           opts.Images.KubeStateMetrics,
		NodeExporter:               opts.Images.NodeExporter,
		RBACProxyImage:             opts.Images.KubeRBACProxy,
		Prometheus:                 opts.Images.Prometheus,
		EndpointMonitoringOperator: opts.Images.EndpointMonitoringOperator,
		ThanosOperator:             opts.Images.ThanosOperator,
	}

	// Fallback to hardcoded image until MCO populates thanos_operator in the images-list ConfigMap (ACM-35775).
	thanosOperatorImage := opts.Images.ThanosOperator
	if thanosOperatorImage == "" {
		thanosOperatorImage = config.ThanosOperatorImage
	}
	ret.ThanosOperator = ThanosOperatorValues{
		Enabled:   opts.ThanosOperatorEnabled,
		IsHub:     opts.IsHub,
		AppName:   config.ThanosOperatorAppName,
		Component: "controller-manager",
		Image:     thanosOperatorImage,
	}

	var patches []MonitoringStackPatchValues
	for _, p := range opts.MonitoringStackPatches {
		var rwList []cooprometheusv1.RemoteWriteSpec
		for _, rwSpec := range p.RemoteWriteSpecs {
			if rwSpec != nil {
				rwList = append(rwList, *rwSpec)
			}
		}
		rwJson, err := json.Marshal(rwList)
		if err != nil {
			return ret, fmt.Errorf("failed to marshal remoteWriteSpec for MonitoringStack patch: %w", err)
		}
		patches = append(patches, MonitoringStackPatchValues{
			Namespace: p.Namespace,
			Name:      p.Name,
			Data:      string(rwJson),
		})
	}
	ret.MonitoringStackPatches = patches
	ret.PrometheusServerRemoteWrite = opts.PrometheusServerRemoteWrite

	// NetworkPolicy egress ports
	platformPorts := []int32{443, 6443}
	if opts.Platform.PrometheusAgent != nil {
		for _, rw := range opts.Platform.PrometheusAgent.Spec.RemoteWrite {
			if port, ok := extractURLPort(string(rw.URL)); ok {
				platformPorts = append(platformPorts, port)
			}
			if rw.ProxyURL != nil {
				if port, ok := extractURLPort(*rw.ProxyURL); ok {
					platformPorts = append(platformPorts, port)
				}
			}
		}
	}
	slices.Sort(platformPorts)
	ret.NetworkPolicy.PlatformAgentEgressPorts = slices.Compact(platformPorts)

	endpointOpPorts := []int32{443, 6443}
	if opts.HubEndpoint != "" {
		if port, ok := extractURLPort(opts.HubEndpoint); ok {
			endpointOpPorts = append(endpointOpPorts, port)
		}
	}
	if ret.AlertmanagerProxyURL != "" {
		if port, ok := extractURLPort(ret.AlertmanagerProxyURL); ok {
			endpointOpPorts = append(endpointOpPorts, port)
		}
	}
	slices.Sort(endpointOpPorts)
	ret.NetworkPolicy.EndpointOpEgressPorts = slices.Compact(endpointOpPorts)

	return ret, nil
}

func extractURLPort(rawURL string) (int32, bool) {
	if rawURL == "" {
		return 0, false
	}
	if !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0, false
	}
	portStr := u.Port()
	if portStr != "" {
		port, err := strconv.ParseInt(portStr, 10, 32)
		if err == nil && port > 0 && port <= 65535 {
			return int32(port), true
		}
		return 0, false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return 443, true
	case "http":
		return 80, true
	}
	return 0, false
}

func buildSecrets(secrets []*corev1.Secret) ([]ConfigValue, error) {
	secretsValue := []ConfigValue{}
	for _, secret := range secrets {
		dataJSON, err := json.Marshal(secret.Data)
		if err != nil {
			return secretsValue, err
		}
		secretValue := ConfigValue{
			Name:        secret.Name,
			Namespace:   secret.Namespace,
			Data:        string(dataJSON),
			Labels:      secret.Labels,
			Annotations: secret.Annotations,
		}
		secretsValue = append(secretsValue, secretValue)
	}
	return secretsValue, nil
}

func buildConfigMaps(configMaps []*corev1.ConfigMap) ([]ConfigValue, error) {
	configMapsValue := []ConfigValue{}
	for _, configMap := range configMaps {
		dataJSON, err := json.Marshal(configMap.Data)
		if err != nil {
			return configMapsValue, err
		}
		configMapValue := ConfigValue{
			Name:        configMap.Name,
			Namespace:   configMap.Namespace,
			Data:        string(dataJSON),
			Labels:      configMap.Labels,
			Annotations: configMap.Annotations,
		}
		configMapsValue = append(configMapsValue, configMapValue)
	}
	return configMapsValue, nil
}

func configureAgentForOCP(agent *cooprometheusv1alpha1.PrometheusAgent) {
	if agent == nil {
		return
	}
	// Add prometheus-ca configmap
	if !slices.Contains(agent.Spec.ConfigMaps, config.PrometheusCAConfigMapName) {
		agent.Spec.ConfigMaps = append(agent.Spec.ConfigMaps, config.PrometheusCAConfigMapName)
	}

	// Add scrape class for ocp-monitoring
	desiredScrapeClass := cooprometheusv1.ScrapeClass{
		Authorization: &cooprometheusv1.Authorization{
			CredentialsFile: "/var/run/secrets/kubernetes.io/serviceaccount/token",
		},
		Name: config.ScrapeClassCfgName,
		TLSConfig: &cooprometheusv1.TLSConfig{
			CAFile: fmt.Sprintf("/etc/prometheus/configmaps/%s/service-ca.crt", config.PrometheusCAConfigMapName),
		},
		Default: ptr.To(true),
	}

	index := slices.IndexFunc(agent.Spec.ScrapeClasses, func(e cooprometheusv1.ScrapeClass) bool {
		return e.Name == desiredScrapeClass.Name
	})

	if index >= 0 {
		// Preserve user-defined MetricRelabelings
		if len(agent.Spec.ScrapeClasses[index].MetricRelabelings) > 0 {
			desiredScrapeClass.MetricRelabelings = agent.Spec.ScrapeClasses[index].MetricRelabelings
		}
		// Replace existing scrape class
		agent.Spec.ScrapeClasses[index] = desiredScrapeClass
	} else {
		// Add new scrape class
		agent.Spec.ScrapeClasses = append(agent.Spec.ScrapeClasses, desiredScrapeClass)
	}
}

func configureKubeRBACProxyTLS(agent *cooprometheusv1alpha1.PrometheusAgent, minVersion, cipherSuites, curvePreferences string) {
	if agent == nil || (minVersion == "" && cipherSuites == "" && curvePreferences == "") {
		return
	}

	for i, container := range agent.Spec.Containers {
		if container.Name == "kube-rbac-proxy" {
			if minVersion != "" {
				agent.Spec.Containers[i].Args = append(agent.Spec.Containers[i].Args,
					fmt.Sprintf("--tls-min-version=%s", minVersion))
			}
			if cipherSuites != "" {
				agent.Spec.Containers[i].Args = append(agent.Spec.Containers[i].Args,
					fmt.Sprintf("--tls-cipher-suites=%s", cipherSuites))
			}
			if curvePreferences != "" {
				agent.Spec.Containers[i].Args = append(agent.Spec.Containers[i].Args,
					fmt.Sprintf("--tls-curve-preferences=%s", curvePreferences))
			}
			return
		}
	}
}

func configureAgentForNonOCP(agent *cooprometheusv1alpha1.PrometheusAgent) {
	if agent == nil {
		return
	}

	desiredScrapeClass := cooprometheusv1.ScrapeClass{
		Authorization: &cooprometheusv1.Authorization{
			CredentialsFile: "/var/run/secrets/kubernetes.io/serviceaccount/token",
		},
		Name:    config.NonOCPScrapeClassName,
		Default: ptr.To(true),
	}

	index := slices.IndexFunc(agent.Spec.ScrapeClasses, func(e cooprometheusv1.ScrapeClass) bool {
		return e.Name == desiredScrapeClass.Name
	})

	if index >= 0 {
		if len(agent.Spec.ScrapeClasses[index].MetricRelabelings) > 0 {
			desiredScrapeClass.MetricRelabelings = agent.Spec.ScrapeClasses[index].MetricRelabelings
		}
		agent.Spec.ScrapeClasses[index] = desiredScrapeClass
	} else {
		agent.Spec.ScrapeClasses = append(agent.Spec.ScrapeClasses, desiredScrapeClass)
	}

	// Remove the kube-rbac-proxy container and the secret volume on non-ocp
	// This is a temporary fix needed since the TLS secret doesn't exists on
	// non-ocp clusters due to being generated by openshift functionality:
	// annotations:
	// service.beta.openshift.io/serving-cert-secret-name:
	// TODO: Actually figure out a way to handle creating the secret on non-ocp clusters.
	idxToRemove := -1
	for index, container := range agent.Spec.Containers {
		if container.Name == "kube-rbac-proxy" {
			idxToRemove = index
			break
		}
	}
	if idxToRemove != -1 {
		agent.Spec.Containers = slices.Delete(agent.Spec.Containers, idxToRemove, idxToRemove+1)
	}

	// Also remove the actual volume
	idxToRemove = -1
	for index, volume := range agent.Spec.Volumes {
		if volume.Name == "kube-rbac-proxy-tls" {
			idxToRemove = index
			break
		}
	}
	if idxToRemove != -1 {
		agent.Spec.Volumes = slices.Delete(agent.Spec.Volumes, idxToRemove, idxToRemove+1)
	}
}

// guardedRuleSpec returns the spec to deploy for rule: user-defined rules get the evaluation
// interval and series limit guardrails enforced, MCO defaults are deployed as-is.
func guardedRuleSpec(rule *prometheusv1.PrometheusRule) prometheusv1.PrometheusRuleSpec {
	if validation.IsMCOManaged(rule) {
		return rule.Spec
	}
	return validation.EnforcePrometheusRuleGuardrails(rule.Spec)
}

func guardedCOORuleSpec(rule *cooprometheusv1.PrometheusRule) cooprometheusv1.PrometheusRuleSpec {
	if validation.IsMCOManaged(rule) {
		return rule.Spec
	}
	return validation.EnforceCOOPrometheusRuleGuardrails(rule.Spec)
}
