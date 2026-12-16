package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/go-logr/logr"
	ocinfrav1 "github.com/openshift/api/config/v1"
	routev1 "github.com/openshift/api/route/v1"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	"github.com/stolostron/multicluster-observability-addon/internal/addon/common"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/remotewrite"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	addonapiv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Namespaces with this label have their PrometheusRules loaded by the OpenShift platform Prometheus.
	clusterMonitoringLabel = "openshift.io/cluster-monitoring"
	crdResourceName        = "customresourcedefinitions"
	mcoaObsAPIRouteName    = "mcoa-observatorium-api"
	remoteWritePathSuffix  = "/api/metrics/v1/default/api/v1/receive"
)

var (
	errInvalidConfigResourcesCount = errors.New("invalid number of configuration resources")
	errUnsupportedAppName          = errors.New("unsupported app name")
	errMissingDesiredConfig        = errors.New("missing desiredConfig in managedClusterAddon.Status.ConfigReferences")
	errMissingRemoteWriteConfig    = errors.New("missing expected remote write spec in the prometheusAgent")
	errMissingRouteHost            = errors.New("MCOA obs-api route has no host")
	errInvalidPullSecretFormat     = errors.New("invalid pullSecret format, expected namespace.name")
)

type OptionsBuilder struct {
	Client client.Client
	Logger logr.Logger
}

func (o *OptionsBuilder) Build(ctx context.Context, mcAddon *addonapiv1beta1.ManagedClusterAddOn, managedCluster *clusterv1.ManagedCluster, opts addon.Options) (Options, error) {
	ret := Options{
		IsHub:                     common.IsHubCluster(managedCluster),
		InstallNamespace:          opts.InstallNamespace,
		InstanceSize:              opts.InstanceSize,
		NodeSelector:              opts.NodeSelector,
		Tolerations:               opts.Tolerations,
		ResourceReqs:              opts.ResourceReqs,
		ProxyConfig:               opts.ProxyConfig,
		NodeExporter:              opts.Platform.Metrics.NodeExporter,
		PlatformAlertsEnabled:     opts.Platform.Metrics.AlertsEnabled,
		UserWorkloadAlertsEnabled: opts.UserWorkloads.Metrics.AlertsEnabled,
		ThanosOperatorEnabled:     opts.ThanosOperatorEnabled,
	}

	ret.ClusterName = managedCluster.Name
	ret.ClusterID = common.GetManagedClusterID(managedCluster)
	ret.HubEndpoint = opts.Platform.Metrics.HubEndpoint.Host // Use the same host as the metrics for alerts forwarding
	isOpenShiftVendor := common.IsOpenShiftVendor(managedCluster)
	ret.IsOpenShiftVendor = isOpenShiftVendor

	if fakeVendor := common.VendorIsOverridden(managedCluster); fakeVendor != "" {
		o.Logger.V(2).Info("Vendor for the managed cluster is overridden. This annotation is for testing prupose only", "managedcluster", managedCluster.Name, "newVendor", fakeVendor)
	}

	// Fetch image overrides (includes the per-cluster registry overrides from
	// the ManagedCluster annotation)
	var err error
	ret.Images, err = config.GetImageOverrides(ctx, o.Client, opts.Registries, managedCluster, o.Logger)
	if err != nil {
		return ret, fmt.Errorf("failed to get image overrides: %w", err)
	}

	// The cluster registries are still needed for the pull secret and for
	// rewriting images embedded in the fetched configuration resources.
	clusterRegs := config.ParseClusterImageRegistries(managedCluster)
	if clusterRegs != nil {
		if clusterRegs.PullSecret != "" {
			if psErr := o.addClusterPullSecret(ctx, &ret.Secrets, clusterRegs.PullSecret); psErr != nil {
				o.Logger.Error(psErr, "failed to add custom pull secret from ManagedCluster annotation, using default")
			}
		}
	}

	// Fetch configuration references
	configResources, err := o.getAvailableConfigResources(ctx, mcAddon)
	if err != nil {
		return ret, fmt.Errorf("failed to get configuration resources: %w", err)
	}

	hubId, err := getClusterID(ctx, o.Client)
	if err != nil {
		return ret, fmt.Errorf("failed to get the hub cluster id: %w", err)
	}
	ret.HubClusterID = hubId

	if err = o.addAlertmanagerMtlsSecrets(ctx, &ret.Secrets, config.GetTrimmedClusterID(hubId), opts, isOpenShiftVendor); err != nil {
		return ret, fmt.Errorf("failed to add alertmanager secrets: %w", err)
	}

	// Build Prometheus agents for platform and user workloads
	if opts.Platform.Metrics.CollectionEnabled {
		if err = o.buildPrometheusAgent(ctx, &ret, configResources, config.PlatformMetricsCollectorApp, false); err != nil {
			return ret, fmt.Errorf("failed to build platform metrics collector: %w", err)
		}

		// Fetch rules and scrape configs
		ret.Platform.ScrapeConfigs = common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](configResources, config.PlatformPrometheusMatchLabels)
		if len(ret.Platform.ScrapeConfigs) == 0 {
			o.Logger.V(2).Info("No scrape configs found for platform metrics")
		}
		ret.Platform.Rules = common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](configResources, config.PlatformPrometheusMatchLabels)
		if ret.IsHub && isOpenShiftVendor {
			ret.Platform.Rules = o.dropRulesEvaluatedByHubPlatformPrometheus(ctx, ret.Platform.Rules)
		}
		if len(ret.Platform.Rules) == 0 {
			o.Logger.V(2).Info("No rules found for platform metrics")
		}

	}

	// Check both if hypershift is enabled and has hosted clusters to limit noisy logs when uwl monitoring is disabled while there is no hostedCluster
	isHypershiftCluster := IsHypershiftEnabled(managedCluster) && HasHostedCLusters(ctx, o.Client, o.Logger)

	if isOpenShiftVendor && opts.UserWorkloads.Metrics.CollectionEnabled {
		if err = o.buildPrometheusAgent(ctx, &ret, configResources, config.UserWorkloadMetricsCollectorApp, isHypershiftCluster); err != nil {
			return ret, fmt.Errorf("failed to build user workloads metrics collector: %w", err)
		}

		// Fetch rules and scrape configs
		ret.UserWorkloads.ScrapeConfigs = common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](configResources, config.UserWorkloadPrometheusMatchLabels)
		if len(ret.UserWorkloads.ScrapeConfigs) == 0 {
			o.Logger.V(2).Info("No scrape configs found for user workloads")
		}
		ret.UserWorkloads.Rules = common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](configResources, config.UserWorkloadPrometheusMatchLabels)
		ret.UserWorkloads.COORules = append(ret.UserWorkloads.COORules, common.FilterResourcesByLabelSelector[*cooprometheusv1.PrometheusRule](configResources, config.UserWorkloadPrometheusMatchLabels)...)
		if len(ret.UserWorkloads.Rules) == 0 && len(ret.UserWorkloads.COORules) == 0 {
			o.Logger.V(2).Info("No rules found for user workloads")
		}
	}

	// The agents are copied from the hub-wide default agents, which carry the
	// original images-list values; resolve them per cluster here (annotation
	// first, AODC registries as the fallback), the same way as the images list.
	clusterRegs.ApplyToPrometheusAgent(ret.Platform.PrometheusAgent, opts.Registries, o.Logger)
	clusterRegs.ApplyToPrometheusAgent(ret.UserWorkloads.PrometheusAgent, opts.Registries, o.Logger)

	if isHypershiftCluster {
		if opts.UserWorkloads.Metrics.CollectionEnabled {
			if err = o.buildHypershiftResources(ctx, &ret, managedCluster, configResources); err != nil {
				return ret, fmt.Errorf("failed to generate hypershift resources: %w", err)
			}
		} else {
			o.Logger.Info("User workload monitoring is needed to monitor Hosted Control Planes managed by the hypershift addon. Ignoring related resources creation.")
		}
	}

	// Read TLS profile (OCP 5.0+ only — the ocm-tls-profile ConfigMap is populated by the
	// OCM registration agent which is not present on older clusters).
	//
	// In Hosted klusterlet mode the registration agent runs on the hub, so the ConfigMap
	// exists only on the hub side. We read it directly from the hub API instead of relying
	// on ManifestWork feedback, and we skip the template so the work agent does not try to
	// observe a resource that will never exist on the spoke.
	isHostedMode := common.IsHostedMode(managedCluster)
	ret.HostedMode = isHostedMode
	if common.IsOCPVersionAtLeast(managedCluster, 5) {
		ret.TLSProfileEnabled = true
		if isHostedMode {
			// Hosted mode: read the ConfigMap directly from the hub API server.
			var cm corev1.ConfigMap
			cmKey := types.NamespacedName{
				Namespace: addoncfg.TLSProfileConfigMapNamespace,
				Name:      addoncfg.TLSProfileConfigMapName,
			}
			switch tlsErr := o.Client.Get(ctx, cmKey, &cm); {
			case tlsErr == nil:
				if v, ok := cm.Data[addoncfg.TLSMinVersionDataKey]; ok {
					ret.TLSMinVersion = v
				}
				if v, ok := cm.Data[addoncfg.TLSCipherSuitesDataKey]; ok {
					ret.TLSCipherSuites = v
				}
				if v, ok := cm.Data[addoncfg.TLSGroupsDataKey]; ok {
					ret.TLSGroups = v
				}
			case apierrors.IsNotFound(tlsErr):
				// ConfigMap not found on hub — fall back to defaults (no TLS restrictions).
				o.Logger.V(2).Info("ocm-tls-profile ConfigMap not found on hub, using defaults", "cluster", managedCluster.Name)
			default:
				return ret, fmt.Errorf("failed to read TLS profile ConfigMap from hub: %w", tlsErr)
			}
		} else {
			// Non-hosted: read TLS profile from ManifestWork feedback on the spoke.
			tlsProfileCM := workv1.ResourceIdentifier{
				Group:     "",
				Resource:  "configmaps",
				Name:      addoncfg.TLSProfileConfigMapName,
				Namespace: addoncfg.TLSProfileConfigMapNamespace,
			}
			var tlsFeedback []workv1.FeedbackValue
			if feedback, tlsErr := common.GetFeedbackValuesForResources(ctx, o.Client, managedCluster.Name, addoncfg.Name, tlsProfileCM); tlsErr != nil {
				return ret, fmt.Errorf("failed to get TLS profile feedback: %w", tlsErr)
			} else {
				tlsFeedback = feedback[tlsProfileCM]
			}
			if minVersionValues := common.FilterFeedbackValuesByName(tlsFeedback, addoncfg.TLSMinVersionFeedbackName); len(minVersionValues) > 0 && minVersionValues[0].Value.String != nil {
				ret.TLSMinVersion = *minVersionValues[0].Value.String
			}
			if cipherValues := common.FilterFeedbackValuesByName(tlsFeedback, addoncfg.TLSCipherSuitesFeedbackName); len(cipherValues) > 0 && cipherValues[0].Value.String != nil {
				ret.TLSCipherSuites = *cipherValues[0].Value.String
			}
			if groupValues := common.FilterFeedbackValuesByName(tlsFeedback, addoncfg.TLSGroupsFeedbackName); len(groupValues) > 0 && groupValues[0].Value.String != nil {
				ret.TLSGroups = *groupValues[0].Value.String
			}
		}
	}

	caTargetName := config.GetHubMtlsCASecretName(config.GetTrimmedClusterID(ret.HubClusterID))
	certTargetName := config.GetHubMtlsCertSecretName(config.GetTrimmedClusterID(ret.HubClusterID))

	var rawPatches []MonitoringStackPatch

	// Process Platform ScrapeConfigs
	if opts.Platform.Metrics.CollectionEnabled && len(ret.Platform.ScrapeConfigs) > 0 {
		var patches []MonitoringStackPatch
		var serverRemoteWrites []cooprometheusv1.RemoteWriteSpec
		ret.Platform.ScrapeConfigs, patches, serverRemoteWrites, err = o.processScrapeConfigs(
			ctx,
			ret.Platform.ScrapeConfigs,
			ret.Platform.PrometheusAgent,
			caTargetName,
			certTargetName,
			&ret.Secrets,
			isOpenShiftVendor,
			config.AlertmanagerPlatformNamespace,
			opts.ProxyConfig.CABundle,
		)
		if err != nil {
			return ret, err
		}
		if isOpenShiftVendor {
			rawPatches = append(rawPatches, patches...)
		} else {
			ret.PrometheusServerRemoteWrite = append(ret.PrometheusServerRemoteWrite, serverRemoteWrites...)
		}
	}

	// Process UserWorkloads ScrapeConfigs (OCP only)
	if isOpenShiftVendor && opts.UserWorkloads.Metrics.CollectionEnabled && len(ret.UserWorkloads.ScrapeConfigs) > 0 {
		var patches []MonitoringStackPatch
		ret.UserWorkloads.ScrapeConfigs, patches, _, err = o.processScrapeConfigs(
			ctx,
			ret.UserWorkloads.ScrapeConfigs,
			ret.UserWorkloads.PrometheusAgent,
			caTargetName,
			certTargetName,
			&ret.Secrets,
			isOpenShiftVendor,
			config.AlertmanagerUWLNamespace,
			opts.ProxyConfig.CABundle,
		)
		if err != nil {
			return ret, err
		}
		rawPatches = append(rawPatches, patches...)
	}

	ret.MonitoringStackPatches = rawPatches

	if isOpenShiftVendor {
		ret.COOInstalled = o.isCOOInstalled(managedCluster)
	}

	if !ret.COOInstalled && (ret.IsPlatformEnabled() || ret.IsUserWorkloadsEnabled()) {
		// If we deploy our own operator, create an annotation to restart it once the CRDs are established.
		if ret.CRDEstablishedAnnotation, err = o.buildCRDEstablishedAnnotation(ctx, managedCluster.Name); err != nil {
			return ret, err
		}
	}

	// Build Thanos components for hub clusters
	if ret.IsHub && opts.ThanosOperatorEnabled {
		if err = o.buildThanosComponents(ctx, &ret); err != nil {
			return ret, fmt.Errorf("failed to build Thanos components: %w", err)
		}
	}

	// Override remote write URL to point to MCOA obs-api when thanos-operator is enabled
	if opts.ThanosOperatorEnabled {
		if err = o.overrideRemoteWriteEndpoint(ctx, &ret); err != nil {
			o.Logger.Error(err, "failed to override remote write endpoint, keeping original")
		}
	}

	return ret, nil
}

// buildPrometheusAgent abstracts the logic of building a Prometheus agent for platform or user workloads
func (o *OptionsBuilder) buildPrometheusAgent(ctx context.Context, opts *Options, configResources []client.Object, appName string, isHypershift bool) error {
	// Fetch Prometheus agent resource
	labelsMatcher := config.PlatformPrometheusMatchLabels
	if appName == config.UserWorkloadMetricsCollectorApp {
		labelsMatcher = config.UserWorkloadPrometheusMatchLabels
	}
	platformAgents := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](configResources, labelsMatcher)
	if len(platformAgents) == 0 {
		// Log a warning and return nil instead of an error to prevent failing the Manifests() build.
		// During uninstallation of the ClusterManagementAddOn, the child configuration resources
		// (like the PrometheusAgent) are garbage collected. Returning nil here ensures that the
		// manifests rendering completes successfully, allowing the addon framework to retrieve,
		// register, and execute the pre-delete cleanup job.
		o.Logger.Info("Warning: invalid number of configuration resources", "error", fmt.Errorf("%w: for application %s, found %d agents with labels %+v", errInvalidConfigResourcesCount, appName, len(platformAgents), labelsMatcher))
		return nil
	}
	if len(platformAgents) > 1 {
		o.Logger.Info("Warning: invalid number of configuration resources", "error", fmt.Errorf("%w: for application %s, found %d agents with labels %+v", errInvalidConfigResourcesCount, appName, len(platformAgents), labelsMatcher))
	}
	agent := platformAgents[0].DeepCopy()

	// ensure the expected remote write config exists
	remoteWriteSpecIdx := slices.IndexFunc(agent.Spec.RemoteWrite, func(e cooprometheusv1.RemoteWriteSpec) bool {
		return e.Name != nil && *e.Name == config.RemoteWriteCfgName
	})
	if remoteWriteSpecIdx == -1 {
		return fmt.Errorf("%w: failed to get the %q remote write spec in agent %s/%s", errMissingRemoteWriteConfig, config.RemoteWriteCfgName, agent.Namespace, agent.Name)
	}

	// add the relabel cfg to all remote write configs
	for i := range agent.Spec.RemoteWrite {
		agent.Spec.RemoteWrite[i].WriteRelabelConfigs = append(agent.Spec.RemoteWrite[i].WriteRelabelConfigs,
			createWriteRelabelConfigs(opts.ClusterName, opts.ClusterID, isHypershift)...)
	}

	// Add proxy configuration to all remoteWrite configurations
	for i := range agent.Spec.RemoteWrite {
		if proxyURL := opts.ProxyConfig.ProxyURLForTarget(string(agent.Spec.RemoteWrite[i].URL)); proxyURL != nil {
			agent.Spec.RemoteWrite[i].ProxyURL = new(proxyURL.String())
			agent.Spec.RemoteWrite[i].NoProxy = new(opts.ProxyConfig.NoProxy)
		}
	}

	// Apply addonDeploymentConfig settings
	agent.Spec.Tolerations = opts.Tolerations
	agent.Spec.NodeSelector = opts.NodeSelector

	for _, resReq := range opts.ResourceReqs {
		if resReq.ContainerID == "statefulsets:"+appName+":prometheus" {
			agent.Spec.Resources = resReq.Resources
		}
	}

	// Set the built agent in the appropriate workload option
	switch appName {
	case config.PlatformMetricsCollectorApp:
		opts.Platform.PrometheusAgent = agent
	case config.UserWorkloadMetricsCollectorApp:
		opts.UserWorkloads.PrometheusAgent = agent
	default:
		return fmt.Errorf("%w: %s", errUnsupportedAppName, appName)
	}

	trimmedClusterID := config.GetTrimmedClusterID(opts.HubClusterID)
	caTargetName := config.GetHubMtlsCASecretName(trimmedClusterID)
	certTargetName := config.GetHubMtlsCertSecretName(trimmedClusterID)

	// Note: We dynamically rename the secrets referenced in the PrometheusAgent (and their corresponding TLSConfig file paths)
	// on the managed cluster to use the caTargetName and certTargetName secret names.
	// This maintains 100% naming consistency with the Alertmanager mTLS secrets deployed across all target namespaces
	// (addon installation namespace, openshift-monitoring, openshift-user-workload-monitoring, and COO namespaces).
	// Crucially, this consistency is what allows the raw metrics transpilation pipeline (processScrapeConfigs) to safely
	// reuse/copy the RemoteWrite configuration specified in the PrometheusAgent when configuring raw metrics collection
	// directly on the source Prometheus servers (since the file paths inside /etc/prometheus/secrets/... will perfectly align).
	for idx, secret := range agent.Spec.Secrets {
		switch secret {
		case config.HubCASecretName:
			agent.Spec.Secrets[idx] = caTargetName
		case config.ClientCertSecretName:
			agent.Spec.Secrets[idx] = certTargetName
		}
	}

	// Dynamically update the main acm-observability remote write TLSFilesConfig paths to use the new target secret names
	mainRw := &agent.Spec.RemoteWrite[remoteWriteSpecIdx]
	if mainRw.TLSConfig != nil {
		mainRw.TLSConfig.CAFile = fmt.Sprintf("/etc/prometheus/secrets/%s/%s", caTargetName, config.MTLSCASecretKey)
		mainRw.TLSConfig.CertFile = fmt.Sprintf("/etc/prometheus/secrets/%s/%s", certTargetName, config.MTLSCertSecretKey)
		mainRw.TLSConfig.KeyFile = fmt.Sprintf("/etc/prometheus/secrets/%s/%s", certTargetName, config.MTLSCertKeySecretKey)
	}

	// Fetch related secrets
	for _, secretName := range agent.Spec.Secrets {
		var sourceName string
		sourceNamespace := agent.Namespace
		if secretName == caTargetName {
			sourceName = config.HubCASecretName
			sourceNamespace = config.HubInstallNamespace
		} else if secretName == certTargetName {
			sourceName = config.ClientCertSecretName
			sourceNamespace = config.HubInstallNamespace
		} else if secretName == config.GetAlertmanagerAccessorSecretName(trimmedClusterID) {
			sourceName = config.AlertmanagerAccessorSecretName
			sourceNamespace = config.HubInstallNamespace
		} else {
			sourceName = secretName
		}

		// empty target namespace result in using default $.Release.Namespace in yaml
		if err := o.addSecret(ctx, &opts.Secrets, sourceName, sourceNamespace, secretName, "", opts.ProxyConfig.CABundle); err != nil {
			return err
		}
	}

	// Fetch related configmaps
	for _, configMapName := range agent.Spec.ConfigMaps {
		// empty target namespace result in using default $.Release.Namespace in yaml
		if err := o.addConfigMap(ctx, &opts.ConfigMaps, configMapName, agent.Namespace, configMapName, ""); err != nil {
			return err
		}
	}

	return nil
}

func (o *OptionsBuilder) buildHypershiftResources(ctx context.Context, opts *Options, managedCluster *clusterv1.ManagedCluster, configResources []client.Object) error {
	etcdScrapeConfigs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](configResources, config.EtcdHcpUserWorkloadPrometheusMatchLabels)
	etcdRules := common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](configResources, config.EtcdHcpUserWorkloadPrometheusMatchLabels)
	apiserverScrapeConfigs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](configResources, config.ApiserverHcpUserWorkloadPrometheusMatchLabels)
	apiserverRules := common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](configResources, config.ApiserverHcpUserWorkloadPrometheusMatchLabels)

	if len(etcdScrapeConfigs) == 0 {
		o.Logger.V(1).Info("no scrapeConfigs found in configuration resources for etcd HPCs", "expectedLabel", fmt.Sprintf("%+v", config.EtcdHcpUserWorkloadPrometheusMatchLabels))
	}

	if len(apiserverScrapeConfigs) == 0 {
		o.Logger.V(1).Info("no scrapeConfigs found in configuration resources for apiserver HPCs", "expectedLabel", fmt.Sprintf("%+v", config.ApiserverHcpUserWorkloadPrometheusMatchLabels))
	}

	hyper := Hypershift{
		Client:         o.Client,
		ManagedCluster: managedCluster,
		Logger:         o.Logger,
	}

	hyperResources, err := hyper.GenerateResources(ctx,
		CollectionConfig{ScrapeConfigs: etcdScrapeConfigs, Rules: etcdRules},
		CollectionConfig{ScrapeConfigs: apiserverScrapeConfigs, Rules: apiserverRules},
	)
	if err != nil {
		return fmt.Errorf("failed to generate hypershift resources: %w", err)
	}

	opts.UserWorkloads.ScrapeConfigs = append(opts.UserWorkloads.ScrapeConfigs, hyperResources.ScrapeConfigs...)
	opts.UserWorkloads.Rules = append(opts.UserWorkloads.Rules, hyperResources.Rules...)
	opts.UserWorkloads.ServiceMonitors = append(opts.UserWorkloads.ServiceMonitors, hyperResources.ServiceMonitors...)
	return nil
}

// mergeCABundle concatenates existing and proxyCA PEM certificate bytes, ensuring a clean newline boundary.
func mergeCABundle(existing, proxyCA []byte) []byte {
	if len(proxyCA) == 0 {
		return existing
	}
	if len(existing) == 0 {
		return bytes.Clone(proxyCA)
	}
	var merged bytes.Buffer
	merged.Write(existing)
	if !bytes.HasSuffix(existing, []byte("\n")) {
		merged.WriteByte('\n')
	}
	merged.Write(proxyCA)
	if !bytes.HasSuffix(proxyCA, []byte("\n")) {
		merged.WriteByte('\n')
	}
	return merged.Bytes()
}

// Simplified addSecret function
// empty target namespace result in using default $.Release.Namespace in yaml
func (o *OptionsBuilder) addSecret(ctx context.Context, secrets *[]*corev1.Secret, secretName, secretNamespace string, targetName string, targetNamespace string, proxyCABundle []byte) error {
	if slices.IndexFunc(*secrets, func(s *corev1.Secret) bool { return s.Name == targetName && s.Namespace == targetNamespace }) != -1 {
		return nil
	}

	secret := &corev1.Secret{}
	if err := o.Client.Get(ctx, types.NamespacedName{Name: secretName, Namespace: secretNamespace}, secret); err != nil {
		return fmt.Errorf("failed to get secret %s in namespace %s: %w", secretName, secretNamespace, err)
	}

	secret = secret.DeepCopy()
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations[addoncfg.AnnotationOriginalResource] = fmt.Sprintf("%s/%s", secret.Namespace, secret.Name)

	secret.Namespace = targetNamespace
	secret.Name = targetName

	if secretName == config.HubCASecretName && len(proxyCABundle) > 0 {
		if secret.Data == nil {
			secret.Data = make(map[string][]byte)
		}
		secret.Data[config.MTLSCASecretKey] = mergeCABundle(secret.Data[config.MTLSCASecretKey], proxyCABundle)
	}

	*secrets = append(*secrets, secret)
	return nil
}

const defaultImagePullSecretName = "open-cluster-management-image-pull-credentials"

// addClusterPullSecret fetches the pull secret referenced in the
// ManagedCluster's image-registries annotation (format: "namespace.name")
// and adds it to the secrets list with the default pull secret name so it
// replaces the one the addon framework would normally deploy.
func (o *OptionsBuilder) addClusterPullSecret(ctx context.Context, secrets *[]*corev1.Secret, pullSecretRef string) error {
	parts := strings.SplitN(pullSecretRef, ".", 2)
	if len(parts) != 2 {
		return fmt.Errorf("%w: %q", errInvalidPullSecretFormat, pullSecretRef)
	}
	namespace, name := parts[0], parts[1]

	secret := &corev1.Secret{}
	if err := o.Client.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, secret); err != nil {
		return fmt.Errorf("failed to get custom pull secret %s/%s: %w", namespace, name, err)
	}

	secret = secret.DeepCopy()
	secret.ResourceVersion = ""
	secret.Name = defaultImagePullSecretName
	secret.Namespace = ""

	*secrets = append(*secrets, secret)
	return nil
}

func (o *OptionsBuilder) addConfigMap(ctx context.Context, configMaps *[]*corev1.ConfigMap, configMapName, configMapNamespace string, targetName string, targetNamespace string) error {
	if slices.IndexFunc(*configMaps, func(cm *corev1.ConfigMap) bool { return cm.Name == targetName && cm.Namespace == targetNamespace }) != -1 {
		return nil
	}

	configMap := &corev1.ConfigMap{}
	if err := o.Client.Get(ctx, types.NamespacedName{Name: configMapName, Namespace: configMapNamespace}, configMap); err != nil {
		return fmt.Errorf("failed to get configmap %s in namespace %s: %w", configMapName, configMapNamespace, err)
	}

	configMap = configMap.DeepCopy()
	if configMap.Annotations == nil {
		configMap.Annotations = map[string]string{}
	}
	configMap.Annotations[addoncfg.AnnotationOriginalResource] = fmt.Sprintf("%s/%s", configMap.Namespace, configMap.Name)

	configMap.Namespace = targetNamespace
	configMap.Name = targetName

	*configMaps = append(*configMaps, configMap)
	return nil
}

func (o *OptionsBuilder) getAvailableConfigResources(ctx context.Context, mcAddon *addonapiv1beta1.ManagedClusterAddOn) ([]client.Object, error) {
	ret := []client.Object{}
	if mcAddon == nil {
		return ret, nil
	}

	for _, cfg := range mcAddon.Status.ConfigReferences {
		var obj client.Object
		switch cfg.Resource {
		case cooprometheusv1alpha1.PrometheusAgentName:
			obj = &cooprometheusv1alpha1.PrometheusAgent{}
		case cooprometheusv1alpha1.ScrapeConfigName:
			obj = &cooprometheusv1alpha1.ScrapeConfig{}
		case prometheusv1.PrometheusRuleName:
			switch cfg.Group {
			case cooprometheusv1.SchemeGroupVersion.Group:
				obj = &cooprometheusv1.PrometheusRule{}
			default:
				obj = &prometheusv1.PrometheusRule{}
			}
		case "configmaps":
			obj = &corev1.ConfigMap{}
		default:
			continue
		}

		if cfg.DesiredConfig == nil {
			return ret, fmt.Errorf("%w: %s from %s/%s", errMissingDesiredConfig, cfg.Resource, mcAddon.Namespace, mcAddon.Name)
		}

		if err := o.Client.Get(ctx, types.NamespacedName{Name: cfg.DesiredConfig.Name, Namespace: cfg.DesiredConfig.Namespace}, obj); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return ret, err
		}

		ret = append(ret, obj)
	}

	return ret, nil
}

// isCOOInstalled returns true if COO is installed on the spoke (by MCOA or externally),
// meaning MCOA should not deploy its own prometheus-operator. It reads ClusterClaims set
// by the endpoint-monitoring-operator.
func (o *OptionsBuilder) isCOOInstalled(managedCluster *clusterv1.ManagedCluster) bool {
	installed, hasReport := common.IsCOOInstalledOnSpoke(managedCluster)
	if !hasReport {
		o.Logger.V(2).Info("no COO ClusterClaim yet, waiting for endpoint operator to report", "cluster", managedCluster.Name)
		return false
	}
	if installed {
		o.Logger.V(2).Info("COO is installed, MCOA will not deploy its own COO resources", "cluster", managedCluster.Name)
		return true
	}
	return false
}

func createWriteRelabelConfigs(clusterName, clusterID string, isHypershiftLocalCluster bool) []cooprometheusv1.RelabelConfig {
	ret := []cooprometheusv1.RelabelConfig{}
	if isHypershiftLocalCluster {
		// Don't overwrite the clusterID label as some are set to the hosted cluster ID (for hosted etcd and apiserver)
		// These rules ensure that the correct management cluster labels are set if the clusterID label differs from the current cluster one.
		// If the clusterID it the current cluster one, nothing is done.
		var isNotHcpTmpLabel cooprometheusv1.LabelName = "__tmp_is_not_hcp"
		ret = append(ret,
			cooprometheusv1.RelabelConfig{
				SourceLabels: []cooprometheusv1.LabelName{config.ClusterIDMetricLabel},
				Regex:        "^$", // Is empty
				TargetLabel:  config.ClusterNameMetricLabel,
				Action:       "replace",
				Replacement:  &clusterName,
			},
			cooprometheusv1.RelabelConfig{
				SourceLabels: []cooprometheusv1.LabelName{config.ClusterIDMetricLabel},
				Regex:        "^$", // Is empty
				TargetLabel:  config.ClusterIDMetricLabel,
				Action:       "replace",
				Replacement:  &clusterID,
			},
			cooprometheusv1.RelabelConfig{
				SourceLabels: []cooprometheusv1.LabelName{config.ClusterIDMetricLabel},
				Regex:        clusterID,
				TargetLabel:  string(isNotHcpTmpLabel),
				Action:       "replace",
				Replacement:  ptr.To("true"),
			},
			cooprometheusv1.RelabelConfig{
				SourceLabels: []cooprometheusv1.LabelName{isNotHcpTmpLabel},
				Regex:        "^$", // Is not the current clusterID and is not empty
				TargetLabel:  config.ManagementClusterIDMetricLabel,
				Action:       "replace",
				Replacement:  &clusterID,
			},
			cooprometheusv1.RelabelConfig{
				SourceLabels: []cooprometheusv1.LabelName{isNotHcpTmpLabel},
				Regex:        "^$", // Is not the current clusterID and is not empty
				TargetLabel:  config.ManagementClusterNameMetricLabel,
				Action:       "replace",
				Replacement:  &clusterName,
			},
		)
	} else {
		// If not hypershift hub, enforce the clusterID and Name on all metrics
		ret = append(ret,
			cooprometheusv1.RelabelConfig{
				Replacement: &clusterName,
				TargetLabel: config.ClusterNameMetricLabel,
				Action:      "replace",
			},
			cooprometheusv1.RelabelConfig{
				Replacement: &clusterID,
				TargetLabel: config.ClusterIDMetricLabel,
				Action:      "replace",
			})
	}

	return append(ret,
		cooprometheusv1.RelabelConfig{
			SourceLabels: []cooprometheusv1.LabelName{"exported_job"},
			TargetLabel:  "job",
			Action:       "replace",
		},
		cooprometheusv1.RelabelConfig{
			SourceLabels: []cooprometheusv1.LabelName{"exported_instance"},
			TargetLabel:  "instance",
			Action:       "replace",
		},
		cooprometheusv1.RelabelConfig{
			Regex:  "exported_job|exported_instance",
			Action: "labeldrop",
		})
}

func (o *OptionsBuilder) addAlertmanagerMtlsSecrets(ctx context.Context, secrets *[]*corev1.Secret, trimmedClusterID string, opts addon.Options, isOCP bool) error {
	// Add secrets based on enabled metric collection
	if opts.Platform.Metrics.CollectionEnabled {
		targetNamespace := config.AlertmanagerPlatformNamespace
		if !isOCP {
			targetNamespace = "" // This is replaced by the default value in the help template that is the installation namespace
		}

		// Copy HubCASecretName (observability-managed-cluster-certs) to hub-mtls-ca-<id>
		caTargetName := config.GetHubMtlsCASecretName(trimmedClusterID)
		if err := o.addSecret(ctx, secrets, config.HubCASecretName, config.HubInstallNamespace, caTargetName, targetNamespace, opts.ProxyConfig.CABundle); err != nil {
			return fmt.Errorf("failed to add platform mtls ca secret: %w", err)
		}

		// Copy ClientCertSecretName (observability-controller...) to hub-mtls-cert-<id>
		certTargetName := config.GetHubMtlsCertSecretName(trimmedClusterID)
		if err := o.addSecret(ctx, secrets, config.ClientCertSecretName, config.HubInstallNamespace, certTargetName, targetNamespace, nil); err != nil {
			return fmt.Errorf("failed to add platform mtls cert secret: %w", err)
		}

		// Copy AlertmanagerAccessorSecretName
		accessorTargetName := config.GetAlertmanagerAccessorSecretName(trimmedClusterID)
		if err := o.addSecret(ctx, secrets, config.AlertmanagerAccessorSecretName, config.HubInstallNamespace, accessorTargetName, targetNamespace, nil); err != nil {
			return fmt.Errorf("failed to add platform accessor secret: %w", err)
		}
	}

	if isOCP && opts.UserWorkloads.Metrics.CollectionEnabled {
		targetNamespace := config.AlertmanagerUWLNamespace

		// Copy HubCASecretName (observability-managed-cluster-certs) to hub-mtls-ca-<id>
		caTargetName := config.GetHubMtlsCASecretName(trimmedClusterID)
		if err := o.addSecret(ctx, secrets, config.HubCASecretName, config.HubInstallNamespace, caTargetName, targetNamespace, opts.ProxyConfig.CABundle); err != nil {
			return fmt.Errorf("failed to add uwl mtls ca secret: %w", err)
		}

		// Copy ClientCertSecretName (observability-controller...) to hub-mtls-cert-<id>
		certTargetName := config.GetHubMtlsCertSecretName(trimmedClusterID)
		if err := o.addSecret(ctx, secrets, config.ClientCertSecretName, config.HubInstallNamespace, certTargetName, targetNamespace, nil); err != nil {
			return fmt.Errorf("failed to add uwl mtls cert secret: %w", err)
		}

		// Copy AlertmanagerAccessorSecretName
		accessorTargetName := config.GetAlertmanagerAccessorSecretName(trimmedClusterID)
		if err := o.addSecret(ctx, secrets, config.AlertmanagerAccessorSecretName, config.HubInstallNamespace, accessorTargetName, targetNamespace, nil); err != nil {
			return fmt.Errorf("failed to add uwl accessor secret: %w", err)
		}
	}

	return nil
}

// processScrapeConfigs filters, mutates, and transpiles scrape configs into MonitoringStack patches when targeted at COO on OCP,
// or directly into Prometheus Server remoteWrite configurations on non-OCP managed clusters.
//
// We return the filtered scrapeConfigs slice in addition to the transpiled remoteWrite patches because
// scrapeConfigs that do NOT have the raw resolution strategy annotation are preserved as-is (not transpiled)
// and must be returned so they can be exported to the managed cluster for standard, downsampled collection
// via the standard Prometheus Agent federation pipeline.
//
// Note: For standard platform/user-workload ScrapeConfigs targeted at the Cluster Monitoring Operator (CMO) ConfigMap,
// updates are managed asynchronously by the endpoint operator. For those, we do not transpile or generate patches;
// instead, we simply append the "-raw" suffix to their "app.kubernetes.io/component" label to ensure the endpoint
// operator recognizes them and updates the CMO ConfigMap correctly, keeping the ScrapeConfig in the returned filtered slice.
func (o *OptionsBuilder) processScrapeConfigs(
	ctx context.Context,
	scrapeConfigs []*cooprometheusv1alpha1.ScrapeConfig,
	agent *cooprometheusv1alpha1.PrometheusAgent,
	caTargetName, certTargetName string,
	secrets *[]*corev1.Secret,
	isOCP bool,
	defaultNamespace string,
	proxyCABundle []byte,
) ([]*cooprometheusv1alpha1.ScrapeConfig, []MonitoringStackPatch, []cooprometheusv1.RemoteWriteSpec, error) {
	var filtered []*cooprometheusv1alpha1.ScrapeConfig
	var serverRemoteWrites []cooprometheusv1.RemoteWriteSpec

	type patchKey struct {
		namespace string
		name      string
	}
	patchMap := make(map[patchKey][]*cooprometheusv1.RemoteWriteSpec)
	var patchKeys []patchKey

	for _, sc := range scrapeConfigs {
		sc = sc.DeepCopy()
		if sc.Annotations == nil {
			sc.Annotations = map[string]string{}
		}

		// 1. Raw Resolution Strategy (OCP & Non-OCP). Standard ScrapeConfigs (without raw strategy) are bypassed and kept as-is.
		if sc.Annotations[config.RawResolutionAnnotation] != config.RawResolutionValue {
			filtered = append(filtered, sc)
			continue
		}

		// Raw scrape configs targeting COO stacks or non-OpenShift clusters are transpiled by MCOA into
		// remote write relabelings, which fails on an invalid match[] selector. Skip the scrape config
		// rather than failing the manifests of the whole cluster: the error is reported on the hub
		// resource by the metrics configuration validation controller. Other raw scrape configs are
		// exported as-is, like any invalid configuration.
		transpiled := !isOCP || len(parseCOOMonitoringStacks(sc.Annotations)) > 0
		if err := remotewrite.ValidateSelectors(sc); transpiled && err != nil {
			o.Logger.V(1).Info("skipping raw scrape config with an invalid match[] selector", "namespace", sc.Namespace, "name", sc.Name, "error", err.Error())
			continue
		}

		if sc.Labels == nil {
			sc.Labels = map[string]string{}
		}
		if comp, ok := sc.Labels[addoncfg.ComponentK8sLabelKey]; ok {
			if !strings.HasSuffix(comp, config.RawLabelSuffix) {
				sc.Labels[addoncfg.ComponentK8sLabelKey] = comp + config.RawLabelSuffix
			}
		}

		// 2. Check for COO target stack annotation (for OCP) or transpile directly for Prometheus Server (for non-OCP)
		if isOCP {
			targetStacks := parseCOOMonitoringStacks(sc.Annotations)
			if len(targetStacks) == 0 {
				// For standard platform/user-workloads on OCP, copy mTLS secrets to the standard target namespace (openshift-monitoring or openshift-user-workload-monitoring)
				// so that the default Prometheus instances can authenticate with the hub.
				if slices.IndexFunc(*secrets, func(s *corev1.Secret) bool { return s.Name == caTargetName && s.Namespace == defaultNamespace }) == -1 {
					if scErr := o.addSecret(ctx, secrets, config.HubCASecretName, config.HubInstallNamespace, caTargetName, defaultNamespace, proxyCABundle); scErr != nil {
						return nil, nil, nil, fmt.Errorf("failed to add standard mtls ca secret to %s: %w", defaultNamespace, scErr)
					}
				}
				if slices.IndexFunc(*secrets, func(s *corev1.Secret) bool { return s.Name == certTargetName && s.Namespace == defaultNamespace }) == -1 {
					if scErr := o.addSecret(ctx, secrets, config.ClientCertSecretName, config.HubInstallNamespace, certTargetName, defaultNamespace, nil); scErr != nil {
						return nil, nil, nil, fmt.Errorf("failed to add standard mtls cert secret to %s: %w", defaultNamespace, scErr)
					}
				}

				// No COO stacks targeted, let it fall through to standard platform export
				filtered = append(filtered, sc)
				continue
			}

			for _, tStack := range targetStacks {
				targetNamespace := tStack.Namespace
				targetName := tStack.Name

				// Copy mTLS secrets to targetNamespace.
				// Note: The outer slices.IndexFunc guards are critical because addSecret appends directly to the output slice.
				// Since multiple ScrapeConfigs can target the exact same COO stack/namespace, the outer guard prevents
				// creating duplicate target secrets in secrets across multiple scrape config iterations.
				if slices.IndexFunc(*secrets, func(s *corev1.Secret) bool { return s.Name == caTargetName && s.Namespace == targetNamespace }) == -1 {
					if scErr := o.addSecret(ctx, secrets, config.HubCASecretName, config.HubInstallNamespace, caTargetName, targetNamespace, proxyCABundle); scErr != nil {
						return nil, nil, nil, fmt.Errorf("failed to add COO mtls ca secret: %w", scErr)
					}
				}
				if slices.IndexFunc(*secrets, func(s *corev1.Secret) bool { return s.Name == certTargetName && s.Namespace == targetNamespace }) == -1 {
					if scErr := o.addSecret(ctx, secrets, config.ClientCertSecretName, config.HubInstallNamespace, certTargetName, targetNamespace, nil); scErr != nil {
						return nil, nil, nil, fmt.Errorf("failed to add COO mtls cert secret: %w", scErr)
					}
				}

				// Transpile to MonitoringStack patch
				rwSpecs, scErr := remotewrite.Transpile(sc, agent)
				if scErr != nil {
					return nil, nil, nil, fmt.Errorf("failed to transpile scrape config %s/%s: %w", sc.Namespace, sc.Name, scErr)
				}
				if len(rwSpecs) == 0 {
					o.Logger.Info("transpilation returned empty remote write specs for raw scrape config, no selectors parsed", "namespace", sc.Namespace, "name", sc.Name)
					continue
				}

				// We must override the agent's TLSFilesConfig (disk files) to use SafeTLSConfig (kubernetes secret selectors).
				// We do this because we rename the deployed secret to limit its name length and prevent duplicated mount
				// paths on the target Prometheus pod.
				for _, spec := range rwSpecs {
					spec.TLSConfig = createSafeTLSConfig(caTargetName, certTargetName)
					spec.Name = ptr.To(getRemoteWriteName(spec.Name, sc.Name))
				}

				key := patchKey{namespace: targetNamespace, name: targetName}
				if _, exists := patchMap[key]; !exists {
					patchKeys = append(patchKeys, key)
				}
				patchMap[key] = append(patchMap[key], rwSpecs...)
			}
			// Since it's targeted for COO, we do NOT export the ScrapeConfig itself to the managed cluster
			continue
		} else {
			// For non-OCP managed clusters, transpile directly for our Prometheus Server (acm-prometheus-k8s)
			rwSpecs, scErr := remotewrite.Transpile(sc, agent)
			if scErr != nil {
				return nil, nil, nil, fmt.Errorf("failed to transpile scrape config %s/%s: %w", sc.Namespace, sc.Name, scErr)
			}
			if len(rwSpecs) == 0 {
				o.Logger.Info("transpilation returned empty remote write specs for raw scrape config, no selectors parsed", "namespace", sc.Namespace, "name", sc.Name)
				continue
			}

			// We must override the agent's TLSFilesConfig (disk files) to use SafeTLSConfig (kubernetes secret selectors).
			// We do this because we rename the deployed secret to limit its name length and prevent duplicated mount
			// paths on the target Prometheus pod.
			for _, spec := range rwSpecs {
				spec.TLSConfig = createSafeTLSConfig(caTargetName, certTargetName)
				spec.Name = ptr.To(getRemoteWriteName(spec.Name, sc.Name))
				serverRemoteWrites = append(serverRemoteWrites, *spec)
			}
			// Since it's transpiled directly into the Prometheus Server's RemoteWrite, we do NOT export the ScrapeConfig itself
			continue
		}
	}

	patches := make([]MonitoringStackPatch, 0, len(patchKeys))
	for _, key := range patchKeys {
		patches = append(patches, MonitoringStackPatch{
			Namespace:        key.namespace,
			Name:             key.name,
			RemoteWriteSpecs: patchMap[key],
		})
	}

	return filtered, patches, serverRemoteWrites, nil
}

// getClusterID is used to get the cluster uid.
func getClusterID(ctx context.Context, c client.Client) (string, error) {
	clusterVersion := &ocinfrav1.ClusterVersion{}
	if err := c.Get(ctx, types.NamespacedName{Name: "version"}, clusterVersion); err != nil {
		return "", fmt.Errorf("failed to get clusterVersion: %w", err)
	}

	return string(clusterVersion.Spec.ClusterID), nil
}

// createSafeTLSConfig generates a TLSConfig configured to use SafeTLSConfig Kubernetes secret selectors.
func createSafeTLSConfig(caTargetName, certTargetName string) *cooprometheusv1.TLSConfig {
	return &cooprometheusv1.TLSConfig{
		CA: cooprometheusv1.SecretOrConfigMap{
			Secret: &corev1.SecretKeySelector{
				Name: caTargetName,
				Key:  config.MTLSCASecretKey,
			},
		},
		Cert: cooprometheusv1.SecretOrConfigMap{
			Secret: &corev1.SecretKeySelector{
				Name: certTargetName,
				Key:  config.MTLSCertSecretKey,
			},
		},
		KeySecret: &corev1.SecretKeySelector{
			Name: certTargetName,
			Key:  config.MTLSCertKeySecretKey,
		},
	}
}

// getRemoteWriteName computes a unique name for the RemoteWrite configuration
// by prefixing the base name (if not already prefixed with "acm-") and
// suffixing the scrape config name to ensure uniqueness.
func getRemoteWriteName(specName *string, scrapeConfigName string) string {
	if specName != nil {
		baseName := *specName
		if !strings.HasPrefix(baseName, "acm-") {
			baseName = "acm-" + baseName
		}
		if scrapeConfigName != "" {
			return fmt.Sprintf("%s-%s", baseName, scrapeConfigName)
		}
		return baseName
	}
	if scrapeConfigName != "" {
		return fmt.Sprintf("acm-%s", scrapeConfigName)
	}
	return config.RemoteWriteCfgName
}

// TargetStack represents a parsed namespace/name COO MonitoringStack target.
type TargetStack struct {
	Namespace string
	Name      string
}

// parseCOOMonitoringStacks parses the coo-monitoring-stacks annotation into a list of TargetStack pairs.
func parseCOOMonitoringStacks(annotations map[string]string) []TargetStack {
	if annotations == nil {
		return nil
	}
	cooStacks, ok := annotations[config.COOMonitoringStacksAnnotation]
	if !ok || cooStacks == "" {
		return nil
	}

	var parsed []TargetStack
	stacks := strings.SplitSeq(cooStacks, ",")
	for stack := range stacks {
		parts := strings.Split(strings.TrimSpace(stack), "/")
		if len(parts) == 2 {
			parsed = append(parsed, TargetStack{
				Namespace: parts[0],
				Name:      parts[1],
			})
		}
	}
	return parsed
}

// buildThanosComponents prepares hub-only Thanos resources.
// Thanos CRs (ThanosStore, etc.) are built programmatically in the thanos package
// and injected via the wrapper; this method only forwards the object storage secret.
func (o *OptionsBuilder) buildThanosComponents(ctx context.Context, opts *Options) error {
	objStoreSecret, err := o.getObjectStorageConfig(ctx)
	if err != nil {
		return fmt.Errorf("failed to get object storage config: %w", err)
	}

	if err := o.addSecret(ctx, &opts.Secrets, objStoreSecret.Name, objStoreSecret.Namespace, objStoreSecret.Name, "", nil); err != nil {
		return fmt.Errorf("failed to add object storage secret: %w", err)
	}

	return nil
}

func (o *OptionsBuilder) overrideRemoteWriteEndpoint(ctx context.Context, opts *Options) error {
	route := &routev1.Route{}
	if err := o.Client.Get(ctx, types.NamespacedName{
		Name:      mcoaObsAPIRouteName,
		Namespace: config.HubInstallNamespace,
	}, route); err != nil {
		return fmt.Errorf("failed to get MCOA obs-api route: %w", err)
	}

	if route.Spec.Host == "" {
		return fmt.Errorf("%w: %s", errMissingRouteHost, mcoaObsAPIRouteName)
	}

	endpoint := "https://" + route.Spec.Host + remoteWritePathSuffix

	for _, agent := range []*cooprometheusv1alpha1.PrometheusAgent{opts.Platform.PrometheusAgent, opts.UserWorkloads.PrometheusAgent} {
		if agent == nil {
			continue
		}
		for i := range agent.Spec.RemoteWrite {
			if agent.Spec.RemoteWrite[i].Name != nil && *agent.Spec.RemoteWrite[i].Name == config.RemoteWriteCfgName {
				agent.Spec.RemoteWrite[i].URL = cooprometheusv1.URL(endpoint)
				// Re-evaluate proxy configuration for the new HTTPS endpoint: the initial proxy selection
				// was resolved against the original URL scheme and host, which may differ (e.g. HTTP vs HTTPS proxy).
				if proxyURL := opts.ProxyConfig.ProxyURLForTarget(endpoint); proxyURL != nil {
					agent.Spec.RemoteWrite[i].ProxyURL = new(proxyURL.String())
					agent.Spec.RemoteWrite[i].NoProxy = new(opts.ProxyConfig.NoProxy)
				} else {
					agent.Spec.RemoteWrite[i].ProxyURL = nil
					agent.Spec.RemoteWrite[i].NoProxy = nil
				}
			}
		}
	}

	return nil
}

func (o *OptionsBuilder) getObjectStorageConfig(ctx context.Context) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	if err := o.Client.Get(ctx, types.NamespacedName{
		Name:      config.ObjectStorageSecretName,
		Namespace: config.HubInstallNamespace,
	}, secret); err != nil {
		return nil, fmt.Errorf("failed to get object storage secret %s/%s: %w", config.HubInstallNamespace, config.ObjectStorageSecretName, err)
	}
	return secret, nil
}

// buildCRDEstablishedAnnotation queries ManifestWork feedback to determine whether the custom
// Prometheus Operator CRDs (PrometheusAgent and ScrapeConfig) are established on the managed cluster.
// When both CRDs are established, it returns a JSON string containing their transition timestamps.
// This is injected into the Prometheus Operator Deployment pod template annotations so that Kubernetes
// performs a rollout restart once CRDs are ready, ensuring Prometheus Operator discovers the CRD schemas
// and initializes its controllers without manual intervention.
func (o *OptionsBuilder) buildCRDEstablishedAnnotation(ctx context.Context, clusterName string) (string, error) {
	promAgentCRD := workv1.ResourceIdentifier{
		Group:    apiextensionsv1.GroupName,
		Resource: crdResourceName,
		Name:     fmt.Sprintf("%s.%s", cooprometheusv1alpha1.PrometheusAgentName, cooprometheusv1alpha1.SchemeGroupVersion.Group),
	}
	scrapeConfigCRD := workv1.ResourceIdentifier{
		Group:    apiextensionsv1.GroupName,
		Resource: crdResourceName,
		Name:     fmt.Sprintf("%s.%s", cooprometheusv1alpha1.ScrapeConfigName, cooprometheusv1alpha1.SchemeGroupVersion.Group),
	}

	feedback, err := common.GetFeedbackValuesForResources(ctx, o.Client, clusterName, addoncfg.Name, promAgentCRD, scrapeConfigCRD)
	if err != nil {
		return "", fmt.Errorf("failed to get feedback for CRDs: %w", err)
	}

	type crdTimestamps struct {
		PrometheusAgent string `json:"prometheusAgent,omitempty"`
		ScrapeConfig    string `json:"scrapeConfig,omitempty"`
	}
	timestamps := crdTimestamps{
		PrometheusAgent: extractCRDEstablishedTime(feedback[promAgentCRD]),
		ScrapeConfig:    extractCRDEstablishedTime(feedback[scrapeConfigCRD]),
	}

	if timestamps.PrometheusAgent != "" && timestamps.ScrapeConfig != "" {
		jsonBytes, err := json.Marshal(timestamps)
		if err != nil {
			return "", fmt.Errorf("failed to marshal CRD timestamps: %w", err)
		}
		return string(jsonBytes), nil
	}

	return "", nil
}

// extractCRDEstablishedTime returns the lastTransitionTime if the CRD status feedback indicates it is established.
func extractCRDEstablishedTime(feedbackValues []workv1.FeedbackValue) string {
	isEstablishedValues := common.FilterFeedbackValuesByName(feedbackValues, addoncfg.IsEstablishedFeedbackName)
	if len(isEstablishedValues) > 0 && isEstablishedValues[0].Value.String != nil && strings.ToLower(*isEstablishedValues[0].Value.String) == "true" {
		lastTransitionTimeValues := common.FilterFeedbackValuesByName(feedbackValues, addoncfg.LastTransitionTimeFeedbackName)
		if len(lastTransitionTimeValues) > 0 && lastTransitionTimeValues[0].Value.String != nil {
			return *lastTransitionTimeValues[0].Value.String
		}
	}
	return ""
}

// dropRulesEvaluatedByHubPlatformPrometheus removes, for the hub's own managed cluster, the platform
// rules that the hub platform Prometheus already evaluates from the hub templates: it loads every
// PrometheusRule of the namespaces labeled openshift.io/cluster-monitoring=true, including the
// templates MCOA copies to managed clusters. Deploying the copy as well would evaluate each rule
// twice. The copy is identical to the template apart from the guardrails, which do not apply to the
// template anyway. Only platform rules are concerned: user workload rules are evaluated by the user
// workload monitoring Prometheus, not by the platform one.
// TODO: remove once the platform Prometheus can be told to ignore the templates (ACM-53176).
func (o *OptionsBuilder) dropRulesEvaluatedByHubPlatformPrometheus(ctx context.Context, rules []*prometheusv1.PrometheusRule) []*prometheusv1.PrometheusRule {
	evaluated := make(map[string]bool)
	isEvaluated := func(namespace string) bool {
		if v, ok := evaluated[namespace]; ok {
			return v
		}
		ns := &corev1.Namespace{}
		if err := o.Client.Get(ctx, types.NamespacedName{Name: namespace}, ns); err != nil {
			// Deploying the copy is the safe default: worst case the rule is evaluated twice.
			o.Logger.V(1).Info("cannot check if the hub platform Prometheus evaluates the rules of the namespace, deploying them", "namespace", namespace, "error", err.Error())
			evaluated[namespace] = false
			return false
		}
		evaluated[namespace] = ns.Labels[clusterMonitoringLabel] == "true"
		return evaluated[namespace]
	}

	return slices.DeleteFunc(rules, func(rule *prometheusv1.PrometheusRule) bool {
		if !isEvaluated(rule.Namespace) {
			return false
		}
		o.Logger.V(2).Info("not deploying platform rule to the hub, already evaluated from its template by the hub platform Prometheus", "namespace", rule.Namespace, "name", rule.Name)
		return true
	})
}
