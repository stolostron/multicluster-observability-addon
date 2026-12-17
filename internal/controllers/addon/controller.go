package addon

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/go-logr/logr"
	otelv1alpha1 "github.com/open-telemetry/opentelemetry-operator/apis/v1alpha1"
	otelv1beta1 "github.com/open-telemetry/opentelemetry-operator/apis/v1beta1"
	loggingv1 "github.com/openshift/cluster-logging-operator/api/observability/v1"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	coomonitoringv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	coomonitoringv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	monitoringv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncommon "github.com/stolostron/multicluster-observability-addon/internal/addon/common"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	addonhelm "github.com/stolostron/multicluster-observability-addon/internal/addon/helm"
	addonmetrics "github.com/stolostron/multicluster-observability-addon/internal/addon/metrics"
	thanosbuilder "github.com/stolostron/multicluster-observability-addon/internal/metrics/thanos"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/rest"
	"open-cluster-management.io/addon-framework/pkg/addonfactory"
	"open-cluster-management.io/addon-framework/pkg/addonmanager"
	"open-cluster-management.io/addon-framework/pkg/agent"
	"open-cluster-management.io/addon-framework/pkg/utils"
	addonapiv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	addonv1alpha1client "open-cluster-management.io/api/client/addon/clientset/versioned"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func NewAddonManager(ctx context.Context, kubeConfig *rest.Config, scheme *runtime.Scheme, logger logr.Logger, httpClient *http.Client, mapper meta.RESTMapper) (addonmanager.AddonManager, error) {
	logger = logger.WithName("addon")

	addonClient, err := addonv1alpha1client.NewForConfigAndClient(kubeConfig, httpClient)
	if err != nil {
		return nil, fmt.Errorf("failed to create addonv1alpha1 client: %w", err)
	}

	mgr, err := addonmanager.New(kubeConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create addon manager: %w", err)
	}

	registrationOption := addon.NewRegistrationOption(utilrand.String(5))

	opts := client.Options{
		Scheme:     scheme,
		Mapper:     mapper,
		HTTPClient: httpClient,
	}

	k8sClient, err := client.New(kubeConfig, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to create new Kubernetes client: %w", err)
	}

	getter := utils.NewAddOnDeploymentConfigGetter(addonClient)

	addonConfigValuesFn := addonfactory.GetAddOnDeploymentConfigValues(
		getter,
		addonfactory.ToAddOnCustomizedVariableValues,
		addonfactory.ToAddOnResourceRequirementsValues,
	)

	agentLogger := logger.WithName("agent")

	configGVRs := []schema.GroupVersionResource{
		{Version: loggingv1.GroupVersion.Version, Group: loggingv1.GroupVersion.Group, Resource: addoncfg.ClusterLogForwardersResource},
		{Version: otelv1beta1.GroupVersion.Version, Group: otelv1beta1.GroupVersion.Group, Resource: addoncfg.OpenTelemetryCollectorsResource},
		{Version: otelv1alpha1.GroupVersion.Version, Group: otelv1alpha1.GroupVersion.Group, Resource: addoncfg.InstrumentationResource},
		{Version: coomonitoringv1alpha1.SchemeGroupVersion.Version, Group: coomonitoringv1alpha1.SchemeGroupVersion.Group, Resource: coomonitoringv1alpha1.PrometheusAgentName},
		{Version: coomonitoringv1alpha1.SchemeGroupVersion.Version, Group: coomonitoringv1alpha1.SchemeGroupVersion.Group, Resource: coomonitoringv1alpha1.ScrapeConfigName},
		{Version: monitoringv1.SchemeGroupVersion.Version, Group: monitoringv1.SchemeGroupVersion.Group, Resource: monitoringv1.PrometheusRuleName},
		utils.AddOnDeploymentConfigGVR,
	}

	cooPrometheusRuleGVR := schema.GroupVersionResource{
		Version:  coomonitoringv1.SchemeGroupVersion.Version,
		Group:    coomonitoringv1.SchemeGroupVersion.Group,
		Resource: coomonitoringv1.PrometheusRuleName,
	}
	if _, mapErr := mapper.RESTMapping(schema.GroupKind{Group: coomonitoringv1.SchemeGroupVersion.Group, Kind: coomonitoringv1.PrometheusRuleKind}); mapErr == nil {
		configGVRs = append(configGVRs, cooPrometheusRuleGVR)
	} else {
		logger.Info("monitoring.rhobs PrometheusRule CRD not found on hub, skipping config GVR registration", "gvr", cooPrometheusRuleGVR)
	}

	mcoaAgentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, "manifests/charts/mcoa").
		WithConfigGVRs(configGVRs...).
		//nolint:contextcheck // AddonHealthCheckerFunc interface does not accept context; prober runs asynchronously across process lifecycle
		WithAgentHealthProber(addon.HealthProber(getter, agentLogger)).
		WithGetValuesFuncs(addonConfigValuesFn, addonhelm.GetValuesFunc(ctx, k8sClient, getter, agentLogger)).
		WithAgentRegistrationOption(registrationOption).
		WithAgentDeployTriggerClusterFilter(shouldTriggerAgentDeploy).
		WithAgentInstallNamespace(
			// Set agent install namespace from addon deployment config if it exists
			utils.AgentInstallNamespaceFromDeploymentConfigFunc(getter),
		).WithScheme(scheme).
		WithTrimCRDDescription().
		BuildHelmAgentAddon()
	if err != nil {
		return nil, fmt.Errorf("failed to build helm agent addon: %w", err)
	}

	thanosObjBuilder := &thanosbuilder.ObjectBuilder{
		Client: k8sClient,
		Logger: agentLogger.WithName("thanos"),
	}

	err = mgr.AddAgent(&AgentAddonWithSortedManifests{
		agent:          mcoaAgentAddon,
		logger:         agentLogger,
		client:         k8sClient,
		getter:         getter,
		objectBuilders: []ObjectBuilder{thanosObjBuilder},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to add mcoa agent to manager: %w", err)
	}

	return mgr, nil
}

type ObjectBuilder interface {
	Build(ctx context.Context, cluster *clusterv1.ManagedCluster, opts addon.Options) ([]runtime.Object, error)
}

type AgentAddonWithSortedManifests struct {
	agent          agent.AgentAddon
	logger         logr.Logger
	client         client.Client
	getter         utils.AddOnDeploymentConfigGetter
	objectBuilders []ObjectBuilder
}

func (a *AgentAddonWithSortedManifests) Manifests(ctx context.Context, cluster *clusterv1.ManagedCluster, mcAddon *addonapiv1beta1.ManagedClusterAddOn) (objects []runtime.Object, err error) {
	start := time.Now()
	defer func() {
		result := addonmetrics.ResultSuccess
		if err != nil {
			result = addonmetrics.ResultError
		}
		addonmetrics.ManifestRenderDuration.WithLabelValues(result).Observe(time.Since(start).Seconds())

		clusterName := ""
		if cluster != nil {
			clusterName = cluster.GetName()
		}
		if clusterName == "" && mcAddon != nil {
			clusterName = mcAddon.GetNamespace()
		}
		addonmetrics.ClusterReconcileTotal.WithLabelValues(clusterName, result).Inc()
	}()

	if err = addoncommon.ValidateConfigNamespaces(mcAddon); err != nil {
		addonmetrics.ManifestRenderErrors.WithLabelValues(addonmetrics.StageValidation).Inc()
		return nil, err
	}
	objects, err = a.agent.Manifests(ctx, cluster, mcAddon)
	if err != nil {
		addonmetrics.ManifestRenderErrors.WithLabelValues(addonmetrics.StageRender).Inc()
		return nil, err
	}

	for i, obj := range objects {
		if ms, ok := obj.(*monitoringv1alpha1.MonitoringStack); ok {
			objects[i] = a.toUnstructuredMonitoringStack(ms)
		}
	}

	if len(a.objectBuilders) > 0 {
		aodc, aodcErr := addoncommon.GetAddOnDeploymentConfig(ctx, a.getter, mcAddon)
		if aodcErr != nil {
			addonmetrics.ManifestRenderErrors.WithLabelValues(addonmetrics.StageRender).Inc()
			err = fmt.Errorf("failed to get AddOnDeploymentConfig: %w", aodcErr)
			return nil, err
		}
		opts, optsErr := addon.BuildOptions(aodc)
		if optsErr != nil {
			addonmetrics.ManifestRenderErrors.WithLabelValues(addonmetrics.StageRender).Inc()
			err = fmt.Errorf("failed to build addon options: %w", optsErr)
			return nil, err
		}

		for _, builder := range a.objectBuilders {
			objs, buildErr := builder.Build(ctx, cluster, opts)
			if buildErr != nil {
				addonmetrics.ManifestRenderErrors.WithLabelValues(addonmetrics.StageRender).Inc()
				err = fmt.Errorf("failed to build programmatic objects: %w", buildErr)
				return nil, err
			}
			objects = append(objects, objs...)
		}
	}

	// Sort the manifests to ensure a stable order of resources, which is crucial for
	// fields like 'orphaningRules' in ManifestWork to prevent constant reconciliations.
	slices.SortStableFunc(objects, func(a, b runtime.Object) int {
		gvkA := a.GetObjectKind().GroupVersionKind()
		gvkB := b.GetObjectKind().GroupVersionKind()

		if n := cmp.Compare(gvkA.Group, gvkB.Group); n != 0 {
			return n
		}
		if n := cmp.Compare(gvkA.Version, gvkB.Version); n != 0 {
			return n
		}
		if n := cmp.Compare(gvkA.Kind, gvkB.Kind); n != 0 {
			return n
		}

		accA, errA := meta.Accessor(a)
		accB, errB := meta.Accessor(b)
		if errA != nil && errB != nil {
			return 0
		}
		if errA != nil {
			return 1
		}
		if errB != nil {
			return -1
		}

		if n := cmp.Compare(accA.GetNamespace(), accB.GetNamespace()); n != 0 {
			return n
		}
		return cmp.Compare(accA.GetName(), accB.GetName())
	})
	return objects, nil
}

func (a *AgentAddonWithSortedManifests) GetAgentAddonOptions() agent.AgentAddonOptions {
	options := a.agent.GetAgentAddonOptions()
	options.ManifestConfigs = addon.ManifestConfigs()
	if installNamespace := options.AgentInstallNamespace; installNamespace != nil {
		// Registration also invokes this callback independently of manifest generation.
		options.AgentInstallNamespace = func(ctx context.Context, mcAddon *addonapiv1beta1.ManagedClusterAddOn) (string, error) {
			if err := addoncommon.ValidateConfigNamespaces(mcAddon); err != nil {
				return "", err
			}
			return installNamespace(ctx, mcAddon)
		}
	}
	return options
}

// toUnstructuredMonitoringStack drops spec.resources/alertmanagerConfig when empty: omitempty does not omit zero-value structs.
func (a *AgentAddonWithSortedManifests) toUnstructuredMonitoringStack(ms *monitoringv1alpha1.MonitoringStack) runtime.Object {
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(ms)
	if err != nil {
		a.logger.Error(err, "failed to convert MonitoringStack to unstructured, empty fields may overwrite spoke values", "name", ms.Name, "namespace", ms.Namespace)
		return ms
	}
	if spec, ok := obj["spec"].(map[string]any); ok {
		if v, ok := spec["resources"].(map[string]any); ok && len(v) == 0 {
			delete(spec, "resources")
		}
		if v, ok := spec["alertmanagerConfig"].(map[string]any); ok && len(v) == 0 {
			delete(spec, "alertmanagerConfig")
		}
	}
	return &unstructured.Unstructured{Object: obj}
}

func shouldTriggerAgentDeploy(old, new *clusterv1.ManagedCluster) bool {
	if old == nil || new == nil {
		return old != new
	}
	return !maps.Equal(old.Labels, new.Labels) ||
		old.Annotations[addoncfg.VendorOverrideAnnotationKey] != new.Annotations[addoncfg.VendorOverrideAnnotationKey] ||
		utils.ClusterImageRegistriesAnnotationChanged(old, new)
}
