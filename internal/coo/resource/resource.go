package resource

import (
	"cmp"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	"github.com/go-logr/logr"
	operatorsv1 "github.com/operator-framework/api/pkg/operators/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	persesv1 "github.com/perses/perses-operator/api/v1alpha1"
	persesv1alpha2 "github.com/perses/perses-operator/api/v1alpha2"
	"github.com/perses/perses/go-sdk/dashboard"
	specdatasource "github.com/perses/spec/go/datasource"
	specplugin "github.com/perses/spec/go/plugin"
	uiplugin "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	"github.com/stolostron/multicluster-observability-addon/internal/addon/common"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	imanifests "github.com/stolostron/multicluster-observability-addon/internal/analytics/incident-detection/manifests"
	cmanifests "github.com/stolostron/multicluster-observability-addon/internal/coo/manifests"
	"github.com/stolostron/multicluster-observability-addon/internal/mcoagateway"
	"github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/acm"
	hcp "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/acm/hosted-control-plane"
	k8sapiserver "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/acm/k8s/apiserver"
	compute "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/acm/k8s/compute"
	k8setcd "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/acm/k8s/etcd"
	networking "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/acm/k8s/networking"
	slo "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/acm/k8s/slo"
	incident_management "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/incident-management"
	"github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/logging"
	rsperses "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/rightsizing"
	"github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/thanos"
	virt "github.com/stolostron/multicluster-observability-addon/pkg/perses/dashboards/virtualization"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	dsThanos             = "rbac-query-proxy-datasource"
	dsPlatformPrometheus = "platform-prometheus-datasource"
	dsLoki               = "loki-datasource"
	clusterLabelName     = ""

	ManagedByLabelValue = "mcoa-hub-resource-reconciler"

	uiPluginName = "monitoring"

	persesDashboardCRDName  = "persesdashboards.perses.dev"
	persesDatasourceCRDName = "persesdatasources.perses.dev"
)

var errUnexpectedObjectType = stderrors.New("unexpected object type, expected *PersesDashboard")

var errPersesWriteVersionNotServed = stderrors.New("write version is not served")

// ErrPersesAPINotReady reports that the hub reconciler deferred Perses writes
// that the API server cannot take yet: a Perses CRD is missing or being
// deleted, a v1alpha1 dashboard write would lose its content, or a dashboard
// apply response lost content. Reconcile returns it only after the rest of
// the pass ran, so the caller retries after a delay instead of failing the
// reconcile.
var ErrPersesAPINotReady = stderrors.New("perses API not ready")

var managedResourceLabels = map[string]string{
	addoncfg.ManagedByK8sLabelKey: ManagedByLabelValue,
}

var thanosVariableMetricRenames = strings.NewReplacer(
	"thanos_build_info", "acm_thanos_build_info",
	"thanos_status", "acm_thanos_status",
	"prometheus_tsdb_head_max_time", "acm_prometheus_tsdb_head_max_time",
)

// HubStackFeatures contains flags indicating which hub-level stack features are enabled.
type HubStackFeatures struct {
	HasDashboards            bool
	HasAnalyticsDashboards   bool
	PersesEnabled            bool
	IncidentDetectionEnabled bool
}

// EvaluateHubStackFeatures evaluates which hub-level stack features are enabled in the addon options.
func EvaluateHubStackFeatures(opts addon.Options) HubStackFeatures {
	metricsUI := cmanifests.EnableUI(opts.Platform.Metrics, true)
	hasDashboards := metricsUI != nil && metricsUI.Enabled

	incidentDetection := imanifests.EnableUI(opts.Platform.AnalyticsOptions.IncidentDetection)
	incidentDetectionEnabled := incidentDetection != nil && incidentDetection.Enabled

	hasAnalyticsDashboards := incidentDetectionEnabled ||
		(opts.Platform.AnalyticsOptions.RightSizing.Delegated &&
			(opts.Platform.AnalyticsOptions.RightSizing.NamespaceEnabled ||
				opts.Platform.AnalyticsOptions.RightSizing.VirtualizationEnabled ||
				opts.Platform.AnalyticsOptions.RightSizing.WorkloadEnabled ||
				opts.Platform.AnalyticsOptions.RightSizing.PodEnabled))

	persesEnabled := hasDashboards || hasAnalyticsDashboards || opts.Platform.Logs.DefaultStack

	return HubStackFeatures{
		HasDashboards:            hasDashboards,
		HasAnalyticsDashboards:   hasAnalyticsDashboards,
		PersesEnabled:            persesEnabled,
		IncidentDetectionEnabled: incidentDetectionEnabled,
	}
}

// HubResourceReconciler reconciles hub-only COO resources (PersesDashboards,
// PersesDatasources, UIPlugin, analytics namespace) directly on the hub,
// independent of the ManifestWork lifecycle.
type HubResourceReconciler struct {
	Client    client.Client
	APIReader client.Reader
	Logger    logr.Logger
	Opts      addon.Options
}

// reader returns APIReader when configured so reads on unwatched hub resources
// bypass the informer cache. Falls back to Client for unit tests that only
// wire a fake client.
func (r *HubResourceReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// readerFor returns APIReader for unwatched hub resource types (Namespace,
// OperatorGroup, Certificate, Secret) and the cached Client for watched types (Subscription,
// PersesDashboard, PersesDatasource, UIPlugin).
func (r *HubResourceReconciler) readerFor(obj client.Object) client.Reader {
	switch obj.(type) {
	case *corev1.Namespace, *operatorsv1.OperatorGroup, *certmanagerv1.Certificate, *corev1.Secret:
		return r.reader()
	default:
		return r.Client
	}
}

func (r *HubResourceReconciler) Reconcile(ctx context.Context, metricsInspectorDeployed, canManageCOO bool) error {
	features := EvaluateHubStackFeatures(r.Opts)
	cooNeeded := features.PersesEnabled && canManageCOO
	hasLokiDatasource := r.Opts.Platform.Logs.DefaultStack

	if cooNeeded {
		if err := r.reconcileCOOOperator(ctx, true); err != nil {
			return fmt.Errorf("failed to reconcile COO operator: %w", err)
		}
	}

	if features.HasAnalyticsDashboards {
		if err := r.ensureAnalyticsNamespace(ctx); err != nil {
			return fmt.Errorf("failed to ensure analytics namespace: %w", err)
		}
	}

	// A wait for the Perses API defers only the writes that the API server
	// cannot take yet. The rest of the pass still runs, and the wait is
	// returned at the end. Any other error stops the pass at once.
	var wait error
	if err := r.reconcileDashboards(ctx, features.PersesEnabled, metricsInspectorDeployed, features.IncidentDetectionEnabled); err != nil {
		if !stderrors.Is(err, ErrPersesAPINotReady) {
			return fmt.Errorf("failed to reconcile dashboards: %w", err)
		}
		wait = err
	}

	if err := r.reconcileDatasources(ctx, features.HasDashboards, features.HasAnalyticsDashboards, hasLokiDatasource); err != nil {
		if !stderrors.Is(err, ErrPersesAPINotReady) {
			return fmt.Errorf("failed to reconcile datasources: %w", err)
		}
		// When both wait, report the dashboard wait: a fixed order keeps the
		// logged reason the same on every pass.
		if wait == nil {
			wait = err
		}
	}

	acmMonitoringEnabled := features.HasDashboards || features.HasAnalyticsDashboards
	if err := r.reconcileUIPlugin(ctx, features.PersesEnabled, acmMonitoringEnabled, features.IncidentDetectionEnabled); err != nil {
		return fmt.Errorf("failed to reconcile UIPlugin: %w", err)
	}

	if !features.HasAnalyticsDashboards {
		if err := r.deleteIfManaged(ctx, &corev1.Namespace{
			Name: addoncfg.AnalyticsNamespace,
		}); err != nil {
			return fmt.Errorf("failed to delete analytics namespace: %w", err)
		}
	}

	// Uninstall COO last — dashboards/datasources must be cleaned up while
	// the Perses CRD conversion webhooks are still running.
	if !cooNeeded {
		if err := r.reconcileCOOOperator(ctx, false); err != nil {
			return fmt.Errorf("failed to reconcile COO operator: %w", err)
		}
	}

	return wait
}

// getPersesCRD reads a Perses CRD from the API server, not from the cache. It
// returns an error wrapping ErrPersesAPINotReady when the CRD is missing or
// being deleted: the API server then rejects new resources of its kind. Any
// other read error is returned without ErrPersesAPINotReady, so it fails the
// reconcile.
func (r *HubResourceReconciler) getPersesCRD(ctx context.Context, name string) (*apiextensionsv1.CustomResourceDefinition, error) {
	crd := &apiextensionsv1.CustomResourceDefinition{}
	if err := r.reader().Get(ctx, client.ObjectKey{Name: name}, crd); err != nil {
		if errors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: waiting for %s", ErrPersesAPINotReady, name)
		}
		return nil, fmt.Errorf("failed to get %s CRD: %w", name, err)
	}
	if crd.DeletionTimestamp != nil {
		return nil, fmt.Errorf("%w: %s is being deleted", ErrPersesAPINotReady, name)
	}
	return crd, nil
}

// checkDashboardWriteReadiness reports whether the API server keeps the
// content of a v1alpha1 PersesDashboard write, the version this reconciler
// writes. It returns:
//   - an error wrapping errPersesWriteVersionNotServed when the CRD does not
//     serve v1alpha1, or no longer lists it. This error fails the reconcile.
//   - otherwise nil when v1alpha1 is the storage version, or when the CRD
//     sets webhook conversion. A webhook that is set but not serving also
//     passes: the dashboard apply then fails with a conversion error, which
//     fails the reconcile.
//   - otherwise an error wrapping ErrPersesAPINotReady when the CRD stores
//     another version and does not set webhook conversion. OLM leaves the CRD
//     this way after it removes the COO CSV. The API server would accept the
//     write and drop the content that the storage version keeps at other
//     paths.
//
// The caller reads the CRD with getPersesCRD, which handles a CRD that is
// missing or being deleted.
func checkDashboardWriteReadiness(crd *apiextensionsv1.CustomResourceDefinition) error {
	writeVersion := persesv1.GroupVersion.Version
	if !slices.ContainsFunc(crd.Spec.Versions, func(version apiextensionsv1.CustomResourceDefinitionVersion) bool {
		return version.Name == writeVersion && version.Served
	}) {
		return fmt.Errorf("%s version %s: %w", crd.Name, writeVersion, errPersesWriteVersionNotServed)
	}
	if slices.ContainsFunc(crd.Spec.Versions, func(version apiextensionsv1.CustomResourceDefinitionVersion) bool {
		return version.Name == writeVersion && version.Storage
	}) {
		return nil
	}

	// With conversion disabled, the API server can accept writes and prune
	// dashboard content that lives at different paths in the storage version.
	if crd.Spec.Conversion == nil || crd.Spec.Conversion.Strategy != apiextensionsv1.WebhookConverter {
		return fmt.Errorf("%w: waiting for %s to configure webhook conversion for %s writes", ErrPersesAPINotReady, crd.Name, writeVersion)
	}
	return nil
}

// --- COO Operator ---

func (r *HubResourceReconciler) reconcileCOOOperator(ctx context.Context, installCOO bool) error {
	if !installCOO {
		for _, obj := range []client.Object{
			&operatorsv1alpha1.Subscription{
				Name:      addoncfg.CooSubscriptionName,
				Namespace: addoncfg.CooSubscriptionNamespace,
			},
			&operatorsv1.OperatorGroup{
				Name:      addoncfg.CooSubscriptionNamespace,
				Namespace: addoncfg.CooSubscriptionNamespace,
			},
			&corev1.Namespace{
				Name: addoncfg.CooSubscriptionNamespace,
			},
		} {
			if err := r.deleteIfManaged(ctx, obj); err != nil {
				return err
			}
		}
		return nil
	}

	ns := &corev1.Namespace{
		APIVersion: "v1", Kind: "Namespace",
		Name: addoncfg.CooSubscriptionNamespace,
		Labels: map[string]string{
			addoncfg.ManagedByK8sLabelKey:     ManagedByLabelValue,
			"openshift.io/cluster-monitoring": "true",
		},
	}
	if err := r.applyResource(ctx, ns); err != nil {
		return fmt.Errorf("failed to apply COO namespace: %w", err)
	}

	og := &operatorsv1.OperatorGroup{
		APIVersion: "operators.coreos.com/v1",
		Kind:       "OperatorGroup",
		Name:       addoncfg.CooSubscriptionNamespace,
		Namespace:  addoncfg.CooSubscriptionNamespace,
		Labels:     managedResourceLabels,
		Spec: operatorsv1.OperatorGroupSpec{
			UpgradeStrategy: operatorsv1.UpgradeStrategyDefault,
		},
	}
	if err := r.applyResource(ctx, og); err != nil {
		return fmt.Errorf("failed to apply COO OperatorGroup: %w", err)
	}

	sub := &operatorsv1alpha1.Subscription{
		APIVersion: "operators.coreos.com/v1alpha1",
		Kind:       "Subscription",
		Name:       addoncfg.CooSubscriptionName,
		Namespace:  addoncfg.CooSubscriptionNamespace,
		Labels: map[string]string{
			addoncfg.ManagedByK8sLabelKey: ManagedByLabelValue,
			addoncfg.ReleaseLabelKey:      addoncfg.Name,
		},
		Spec: &operatorsv1alpha1.SubscriptionSpec{
			Channel:                addoncfg.CooSubscriptionChannel,
			InstallPlanApproval:    operatorsv1alpha1.ApprovalAutomatic,
			Package:                addoncfg.CooSubscriptionName,
			CatalogSource:          cmp.Or(r.Opts.COO.CatalogSource, addoncfg.DefaultCooCatalogSource),
			CatalogSourceNamespace: cmp.Or(r.Opts.COO.CatalogSourceNamespace, addoncfg.DefaultCooCatalogSourceNamespace),
		},
	}
	if err := r.applyResource(ctx, sub); err != nil {
		return fmt.Errorf("failed to apply COO Subscription: %w", err)
	}

	return nil
}

// --- Analytics namespace ---

func (r *HubResourceReconciler) ensureAnalyticsNamespace(ctx context.Context) error {
	ns := &corev1.Namespace{
		APIVersion: "v1", Kind: "Namespace",
		Name:   addoncfg.AnalyticsNamespace,
		Labels: managedResourceLabels,
	}
	existing := &corev1.Namespace{}
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(ns), existing); err != nil {
		if !errors.IsNotFound(err) {
			return fmt.Errorf("failed to get namespace %s: %w", ns.Name, err)
		}
		if err := r.Client.Create(ctx, ns); err != nil && !errors.IsAlreadyExists(err) {
			return fmt.Errorf("failed to create namespace %s: %w", ns.Name, err)
		}
		r.Logger.Info("created namespace", "name", ns.Name)
	}
	return nil
}

// --- UIPlugin ---

func (r *HubResourceReconciler) reconcileUIPlugin(ctx context.Context, persesEnabled, acmMonitoringEnabled, incidentDetectionEnabled bool) error {
	monitoringUINeeded := persesEnabled || incidentDetectionEnabled

	if !monitoringUINeeded {
		return r.deleteIfManaged(ctx, &uiplugin.UIPlugin{
			Name: uiPluginName,
		})
	}

	desired := &uiplugin.UIPlugin{
		APIVersion: "observability.openshift.io/v1alpha1",
		Kind:       "UIPlugin",
		Name:       uiPluginName,
		Labels:     managedResourceLabels,
		Spec: uiplugin.UIPluginSpec{
			Type: uiplugin.TypeMonitoring,
			Monitoring: &uiplugin.MonitoringConfig{
				Perses: &uiplugin.PersesReference{Enabled: persesEnabled},
			},
		},
	}

	// Metrics and analytics dashboards use the ACM monitoring backends.
	if acmMonitoringEnabled {
		desired.Spec.Monitoring.ACM = &uiplugin.AdvancedClusterManagementReference{
			Enabled: true,
			Alertmanager: uiplugin.AlertmanagerReference{
				Url: "https://alertmanager.open-cluster-management-observability.svc:9095",
			},
			ThanosQuerier: uiplugin.ThanosQuerierReference{
				Url: "https://rbac-query-proxy.open-cluster-management-observability.svc:8443",
			},
		}
	}

	if incidentDetectionEnabled {
		desired.Spec.Monitoring.Incidents = &uiplugin.IncidentsReference{Enabled: true}
	}

	return r.applyResource(ctx, desired)
}

// --- Datasources ---

func (r *HubResourceReconciler) reconcileDatasources(ctx context.Context, hasDashboards, hasAnalyticsDashboards, hasLokiDatasource bool) error {
	if hasDashboards || hasAnalyticsDashboards || hasLokiDatasource {
		// While the CRD is missing or being deleted, the API server takes no
		// new datasources, and it deletes the existing ones with the CRD.
		if _, err := r.getPersesCRD(ctx, persesDatasourceCRDName); err != nil {
			return err
		}
	}

	if hasDashboards {
		if err := r.applyResource(ctx, buildRBACQueryProxyDatasource(addoncfg.InstallNamespace)); err != nil {
			return fmt.Errorf("failed to apply rbac-query-proxy datasource: %w", err)
		}
		if err := r.applyResource(ctx, buildPlatformPrometheusDatasource(addoncfg.InstallNamespace)); err != nil {
			return fmt.Errorf("failed to apply platform-prometheus datasource: %w", err)
		}
	} else {
		for _, name := range []string{dsThanos, dsPlatformPrometheus} {
			if err := r.deleteIfManaged(ctx, &persesv1.PersesDatasource{
				Name: name, Namespace: addoncfg.InstallNamespace,
			}); err != nil {
				return err
			}
		}
	}

	if hasAnalyticsDashboards {
		if err := r.applyResource(ctx, buildRBACQueryProxyDatasource(addoncfg.AnalyticsNamespace)); err != nil {
			return fmt.Errorf("failed to apply analytics datasource: %w", err)
		}
	} else {
		if err := r.deleteIfManaged(ctx, &persesv1.PersesDatasource{
			Name: dsThanos, Namespace: addoncfg.AnalyticsNamespace,
		}); err != nil {
			return err
		}
	}

	if hasLokiDatasource {
		cert, err := mcoagateway.BuildPersesLokiClientCertificate()
		if err != nil {
			return fmt.Errorf("failed to build Perses Loki client certificate: %w", err)
		}
		cert.Labels = managedResourceLabels
		cert.Spec.SecretTemplate = &certmanagerv1.CertificateSecretTemplate{Labels: managedResourceLabels}
		if err := r.applyResource(ctx, cert); err != nil {
			return fmt.Errorf("failed to apply Perses Loki client certificate: %w", err)
		}
		if err := r.applyResource(ctx, buildLokiDatasource(addoncfg.InstallNamespace)); err != nil {
			return fmt.Errorf("failed to apply loki datasource: %w", err)
		}
	} else {
		if err := r.deleteIfManaged(ctx, &persesv1.PersesDatasource{
			ObjectMeta: metav1.ObjectMeta{Name: dsLoki, Namespace: addoncfg.InstallNamespace},
		}); err != nil {
			return err
		}
		if err := r.deleteIfManaged(ctx, &certmanagerv1.Certificate{
			ObjectMeta: metav1.ObjectMeta{Name: mcoagateway.DefaultPersesLokiClientMTLSSecretName, Namespace: addoncfg.InstallNamespace},
		}); err != nil {
			return err
		}
		if err := r.deleteIfManaged(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: mcoagateway.DefaultPersesLokiClientMTLSSecretName, Namespace: addoncfg.InstallNamespace},
		}); err != nil {
			return err
		}
	}

	return nil
}

func buildRBACQueryProxyDatasource(namespace string) *persesv1.PersesDatasource {
	return &persesv1.PersesDatasource{
		APIVersion: "perses.dev/v1alpha1", Kind: "PersesDatasource",
		Name:      dsThanos,
		Namespace: namespace,
		Labels:    managedResourceLabels,
		Spec: persesv1.DatasourceSpec{
			Client: &persesv1.Client{
				TLS: &persesv1.TLS{
					Enable: true,
					CaCert: &persesv1.Certificate{
						Type:     persesv1.SecretSourceTypeFile,
						CertPath: "/ca/service-ca.crt",
					},
				},
			},
			Config: persesv1.Datasource{
				Spec: specdatasource.Spec{
					Default: false,
					Plugin: specplugin.Plugin{
						Kind: "PrometheusDatasource",
						Spec: map[string]any{
							"scrapeInterval": "5m",
							"proxy": map[string]any{
								"kind": "HTTPProxy",
								"spec": map[string]any{
									"url": "http://rbac-query-proxy.open-cluster-management-observability.svc.cluster.local:8080",
								},
							},
						},
					},
				},
			},
		},
	}
}

func buildPlatformPrometheusDatasource(namespace string) *persesv1.PersesDatasource {
	return &persesv1.PersesDatasource{
		APIVersion: "perses.dev/v1alpha1", Kind: "PersesDatasource",
		Name:      dsPlatformPrometheus,
		Namespace: namespace,
		Labels:    managedResourceLabels,
		Spec: persesv1.DatasourceSpec{
			Client: &persesv1.Client{
				TLS: &persesv1.TLS{
					Enable: true,
					CaCert: &persesv1.Certificate{
						Type:     persesv1.SecretSourceTypeFile,
						CertPath: "/ca/service-ca.crt",
					},
				},
			},
			Config: persesv1.Datasource{
				Spec: specdatasource.Spec{
					Default: false,
					Plugin: specplugin.Plugin{
						Kind: "PrometheusDatasource",
						Spec: map[string]any{
							"proxy": map[string]any{
								"kind": "HTTPProxy",
								"spec": map[string]any{
									"url":    "https://thanos-querier.openshift-monitoring.svc.cluster.local:9091",
									"secret": "platform-prometheus-datasource-secret",
								},
							},
							"scrapeInterval": "5m",
						},
					},
				},
			},
		},
	}
}

func buildLokiDatasource(namespace string) *persesv1.PersesDatasource {
	return &persesv1.PersesDatasource{
		TypeMeta: metav1.TypeMeta{APIVersion: "perses.dev/v1alpha1", Kind: "PersesDatasource"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      dsLoki,
			Namespace: namespace,
			Labels:    managedResourceLabels,
		},
		Spec: persesv1.DatasourceSpec{
			Client: &persesv1.Client{
				TLS: &persesv1.TLS{
					Enable: true,
					CaCert: &persesv1.Certificate{
						SecretSource: persesv1.SecretSource{
							Type: persesv1.SecretSourceTypeSecret,
							Name: mcoagateway.DefaultStorageMTLSSecretName,
						},
						CertPath: "ca.crt",
					},
					UserCert: &persesv1.Certificate{
						SecretSource: persesv1.SecretSource{
							Type: persesv1.SecretSourceTypeSecret,
							Name: mcoagateway.DefaultPersesLokiClientMTLSSecretName,
						},
						CertPath:       "tls.crt",
						PrivateKeyPath: "tls.key",
					},
				},
			},
			Config: persesv1.Datasource{
				Spec: specdatasource.Spec{
					Default: false,
					Plugin: specplugin.Plugin{
						Kind: "LokiDatasource",
						Spec: map[string]any{
							"proxy": map[string]any{
								"kind": "HTTPProxy",
								"spec": map[string]any{
									"url":    "https://mcoa-observability-observatorium-api." + addoncfg.InstallNamespace + ".svc:8080/api/logs/v1",
									"secret": dsLoki + "-secret",
								},
							},
						},
					},
				},
			},
		},
	}
}

// --- Common helpers ---

func (r *HubResourceReconciler) applyResource(ctx context.Context, obj client.Object) error {
	if err := common.ServerSideApply(ctx, r.Client, obj, nil); err != nil {
		return fmt.Errorf("failed to apply %T %s/%s: %w",
			obj, obj.GetNamespace(), obj.GetName(), err)
	}
	return nil
}

func (r *HubResourceReconciler) deleteIfManaged(ctx context.Context, obj client.Object) error {
	existing := obj.DeepCopyObject().(client.Object)
	if err := r.readerFor(obj).Get(ctx, client.ObjectKeyFromObject(obj), existing); err != nil {
		if errors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil
		}
		return fmt.Errorf("failed to get %T %s/%s: %w",
			obj, obj.GetNamespace(), obj.GetName(), err)
	}
	if existing.GetLabels()[addoncfg.ManagedByK8sLabelKey] != ManagedByLabelValue {
		return nil
	}
	if err := r.Client.Delete(ctx, existing); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("failed to delete %T %s/%s: %w",
			obj, obj.GetNamespace(), obj.GetName(), err)
	}
	r.Logger.Info("deleted managed resource",
		"kind", fmt.Sprintf("%T", obj),
		"namespace", obj.GetNamespace(), "name", obj.GetName())
	return nil
}

// --- Dashboards ---

// reconcileDashboards applies the desired dashboards and deletes the orphans.
// While Perses is enabled, it returns an error wrapping ErrPersesAPINotReady
// when the dashboard writes have to wait. The orphan cleanup still runs then,
// unless the dashboard CRD is missing or being deleted.
func (r *HubResourceReconciler) reconcileDashboards(ctx context.Context, persesEnabled, metricsInspectorDeployed, incidentDetectionEnabled bool) error {
	desired := r.buildDesiredDashboards(metricsInspectorDeployed, incidentDetectionEnabled)

	// Collect all desired names before any write, so the cleanup never deletes
	// a desired dashboard that this pass did not apply.
	desiredNames := make(map[string]struct{}, len(desired))
	for i := range desired {
		desiredNames[desired[i].Namespace+"/"+desired[i].Name] = struct{}{}
	}

	var wait error
	if persesEnabled {
		crd, err := r.getPersesCRD(ctx, persesDashboardCRDName)
		if err != nil {
			// Skip the cleanup too: the API server deletes the dashboards with
			// their CRD, and a cached List of a kind whose CRD is gone can block.
			return err
		}
		err = checkDashboardWriteReadiness(crd)
		if err == nil {
			err = r.applyDashboards(ctx, desired)
		}
		if err != nil && !stderrors.Is(err, ErrPersesAPINotReady) {
			return err
		}
		wait = err
	}

	if err := r.cleanupOrphanDashboards(ctx, desiredNames); err != nil {
		return err
	}
	return wait
}

// applyDashboards applies the dashboards in order. It stops at the first apply
// response that lost dashboard content and returns an error wrapping
// ErrPersesAPINotReady: the write reached an API server that has yet to
// observe the CRD update, so the next dashboards would lose theirs too.
func (r *HubResourceReconciler) applyDashboards(ctx context.Context, dashboards []persesv1.PersesDashboard) error {
	for i := range dashboards {
		db := &dashboards[i]
		variables, panels := len(db.Spec.Variables), len(db.Spec.Panels)
		if err := r.applyResource(ctx, db); err != nil {
			return fmt.Errorf("failed to apply dashboard %s/%s: %w", db.Namespace, db.Name, err)
		}
		if len(db.Spec.Variables) < variables || len(db.Spec.Panels) < panels {
			return fmt.Errorf("%w: apply for dashboard %s/%s returned %d of %d variables and %d of %d panels",
				ErrPersesAPINotReady, db.Namespace, db.Name, len(db.Spec.Variables), variables, len(db.Spec.Panels), panels)
		}
	}
	return nil
}

func (r *HubResourceReconciler) cleanupOrphanDashboards(ctx context.Context, desiredNames map[string]struct{}) error {
	knownNames := allPossibleDashboardNames()

	for _, ns := range []string{addoncfg.InstallNamespace, addoncfg.AnalyticsNamespace} {
		existingList := &persesv1.PersesDashboardList{}
		if err := r.Client.List(ctx, existingList, client.InNamespace(ns)); err != nil {
			if errors.IsNotFound(err) || meta.IsNoMatchError(err) {
				continue
			}
			return fmt.Errorf("failed to list dashboards in %s: %w", ns, err)
		}

		for i := range existingList.Items {
			db := &existingList.Items[i]
			key := db.Namespace + "/" + db.Name
			if _, isDesired := desiredNames[key]; isDesired {
				continue
			}
			if _, isKnown := knownNames[db.Name]; !isKnown {
				continue
			}
			if err := r.Client.Delete(ctx, db); err != nil && !errors.IsNotFound(err) {
				return fmt.Errorf("failed to delete orphan dashboard %s: %w", key, err)
			}
			r.Logger.Info("deleted orphan PersesDashboard", "namespace", db.Namespace, "name", db.Name)
		}
	}

	return nil
}

var (
	knownDashboardNames     map[string]struct{}
	knownDashboardNamesOnce sync.Once
)

// retiredDashboardNames lists dashboard CR names that a previous builder used
// to produce but no current builder emits anymore. cleanupOrphanDashboards
// only deletes names it recognizes, so without this a retired dashboard would
// never be cleaned up and would linger alongside its replacement after an
// upgrade.
var retiredDashboardNames = map[string]struct{}{
	"api-server-overview": {}, // replaced by k8s-apiserver (ACM-50282)
	"etcd-overview":       {}, // replaced by k8s-etcd
}

func allPossibleDashboardNames() map[string]struct{} {
	knownDashboardNamesOnce.Do(func() {
		allBuilders := []func() ([]persesv1.PersesDashboard, error){
			buildACMPersesDashboards,
			buildK8sPersesDashboards,
			buildThanosPersesDashboards,
			buildMetricsInspectorPersesDashboards,
			buildLokiPersesDashboards,
			buildIncidentDetectionPersesDashboards,
			buildNamespaceRSPersesDashboards,
			buildVMRSPersesDashboards,
			buildWorkloadRSPersesDashboards(true),
			buildPodRSPersesDashboards,
			buildVirtualizationPersesDashboards,
		}

		knownDashboardNames = map[string]struct{}{}
		for name := range retiredDashboardNames {
			knownDashboardNames[name] = struct{}{}
		}
		for _, fn := range allBuilders {
			dbs, err := fn()
			if err != nil {
				continue
			}
			for _, db := range dbs {
				knownDashboardNames[db.Name] = struct{}{}
			}
		}
	})
	return knownDashboardNames
}

func (r *HubResourceReconciler) buildDesiredDashboards(metricsInspectorDeployed, incidentDetectionEnabled bool) []persesv1.PersesDashboard {
	var dashboards []persesv1.PersesDashboard

	metricsUI := cmanifests.EnableUI(r.Opts.Platform.Metrics, true)
	if metricsUI != nil && metricsUI.Enabled {
		dashboards = r.appendDashboards(dashboards, "ACM", buildACMPersesDashboards)
		dashboards = r.appendDashboards(dashboards, "K8s", buildK8sPersesDashboards)
		dashboards = r.appendDashboards(dashboards, "Thanos", buildThanosPersesDashboards)
		dashboards = r.appendDashboards(dashboards, "virtualization", buildVirtualizationPersesDashboards)
		// These dashboards only query metrics produced by the metrics inspector.
		if metricsInspectorDeployed {
			dashboards = r.appendDashboards(dashboards, "metrics-inspector", buildMetricsInspectorPersesDashboards)
		}
	}

	if incidentDetectionEnabled {
		dashboards = r.appendDashboards(dashboards, "incident-detection", buildIncidentDetectionPersesDashboards)
	}
	if r.Opts.Platform.Logs.DefaultStack {
		dashboards = r.appendDashboards(dashboards, "Loki", buildLokiPersesDashboards)
	}

	if r.Opts.Platform.AnalyticsOptions.RightSizing.Delegated {
		if r.Opts.Platform.AnalyticsOptions.RightSizing.NamespaceEnabled {
			dashboards = r.appendDashboards(dashboards, "namespace-rightsizing", buildNamespaceRSPersesDashboards)
		}
		if r.Opts.Platform.AnalyticsOptions.RightSizing.VirtualizationEnabled {
			dashboards = r.appendDashboards(dashboards, "vm-rightsizing", buildVMRSPersesDashboards)
		}
		if r.Opts.Platform.AnalyticsOptions.RightSizing.WorkloadEnabled {
			dashboards = r.appendDashboards(dashboards, "workload-rightsizing", buildWorkloadRSPersesDashboards(r.Opts.Platform.AnalyticsOptions.RightSizing.PodEnabled))
		}
		if r.Opts.Platform.AnalyticsOptions.RightSizing.PodEnabled {
			dashboards = r.appendDashboards(dashboards, "pod-rightsizing", buildPodRSPersesDashboards)
		}
	}

	return dashboards
}

func (r *HubResourceReconciler) appendDashboards(dashboards []persesv1.PersesDashboard, group string, buildFn func() ([]persesv1.PersesDashboard, error)) []persesv1.PersesDashboard {
	dbs, err := buildFn()
	if err != nil {
		r.Logger.Error(err, "failed to build dashboards, skipping group", "group", group)
		return dashboards
	}
	return append(dashboards, dbs...)
}

// --- Dashboard builders ---

type dashboardBuilderFunc func(project string, datasource string, clusterLabelName string) (dashboard.Builder, error)

func buildFromBuilders(builders []dashboardBuilderFunc, datasource, namespace string) ([]persesv1.PersesDashboard, error) {
	var result []persesv1.PersesDashboard
	for _, fn := range builders {
		db, err := fn(namespace, datasource, clusterLabelName)
		if err != nil {
			return nil, fmt.Errorf("failed to build dashboard: %w", err)
		}
		result = append(result, toDashboardCR(db, namespace))
	}
	return result, nil
}

func toDashboardCR(builder dashboard.Builder, namespace string) persesv1.PersesDashboard {
	lbls := map[string]string{
		"app.kubernetes.io/name":      "perses-dashboard",
		"app.kubernetes.io/instance":  builder.Dashboard.Metadata.Name,
		"app.kubernetes.io/part-of":   "perses-operator",
		"app.kubernetes.io/component": "dashboard",
		addoncfg.ManagedByK8sLabelKey: ManagedByLabelValue,
	}

	return persesv1.PersesDashboard{
		APIVersion: "perses.dev/v1alpha1",
		Kind:       "PersesDashboard",
		Name:       builder.Dashboard.Metadata.Name,
		Namespace:  namespace,
		Labels:     lbls,
		Spec: persesv1.Dashboard{
			Spec: builder.Dashboard.Spec,
		},
	}
}

func runtimeObjectsToDashboardCRs(objs []runtime.Object, namespace string) ([]persesv1.PersesDashboard, error) {
	var result []persesv1.PersesDashboard
	for _, obj := range objs {
		var db *persesv1.PersesDashboard
		switch t := obj.(type) {
		case *persesv1.PersesDashboard:
			db = t
		case *persesv1alpha2.PersesDashboard:
			// community-mixins emits v1alpha2 PersesDashboards; convert them
			// to the v1alpha1 CRs this reconciler applies on the hub.
			db = &persesv1.PersesDashboard{}
			if err := db.ConvertFrom(t); err != nil {
				return nil, fmt.Errorf("failed to convert PersesDashboard %q from v1alpha2 to v1alpha1: %w", t.Name, err)
			}
			db.TypeMeta = metav1.TypeMeta{Kind: "PersesDashboard", APIVersion: "perses.dev/v1alpha1"}
		default:
			return nil, fmt.Errorf("%w: got %T", errUnexpectedObjectType, obj)
		}
		if db.Labels == nil {
			db.Labels = map[string]string{}
		}
		db.Labels[addoncfg.ManagedByK8sLabelKey] = ManagedByLabelValue
		db.Namespace = namespace
		result = append(result, *db)
	}
	return result, nil
}

func buildACMPersesDashboards() ([]persesv1.PersesDashboard, error) {
	return buildFromBuilders([]dashboardBuilderFunc{
		acm.BuildClusterResourceUse,
		acm.BuildNodeResourceUse,
		acm.BuildACMOptimizationOverview,
		acm.BuildACMClustersOverview,
		acm.BuildACMAlertAnalysis,
		acm.BuildACMAlertsByCluster,
		acm.BuildACMClustersByAlert,
		hcp.BuildACMHCPOverview,
		hcp.BuildACMHCPResources,
		slo.BuildSLOAPIServer,
		slo.BuildSLOAPIServerCluster,
		networking.BuildNetworkingCluster,
		networking.BuildNetworkingNamespacePods,
		networking.BuildNetworkingNode,
		networking.BuildNetworkingPod,
		compute.BuildComputeCluster,
		compute.BuildComputeNamespacePods,
		compute.BuildComputeNamespaceWorkloads,
		compute.BuildComputeNodePods,
		compute.BuildComputePod,
		compute.BuildComputeWorkload,
	}, dsThanos, addoncfg.InstallNamespace)
}

func buildThanosPersesDashboards() ([]persesv1.PersesDashboard, error) {
	objs, err := thanos.BuildThanosDashboards(addoncfg.InstallNamespace, dsPlatformPrometheus, clusterLabelName)
	if err != nil {
		return nil, fmt.Errorf("failed to build Thanos dashboards: %w", err)
	}

	dbs, err := runtimeObjectsToDashboardCRs(objs, addoncfg.InstallNamespace)
	if err != nil {
		return nil, err
	}
	for i := range dbs {
		specBytes, err := json.Marshal(dbs[i].Spec)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal Thanos dashboard %s spec: %w", dbs[i].Name, err)
		}
		replaced := thanosVariableMetricRenames.Replace(string(specBytes))
		var spec persesv1.Dashboard
		if err := json.Unmarshal([]byte(replaced), &spec); err != nil {
			return nil, fmt.Errorf("failed to unmarshal Thanos dashboard %s spec: %w", dbs[i].Name, err)
		}
		dbs[i].Spec = spec
	}
	return dbs, nil
}

func buildK8sPersesDashboards() ([]persesv1.PersesDashboard, error) {
	type multiBuilder struct {
		fn   func(string, string, string) ([]runtime.Object, error)
		name string
	}
	builders := []multiBuilder{
		{acm.BuildK8sDashboards, "Kubernetes"},
	}

	var result []persesv1.PersesDashboard
	for _, b := range builders {
		objs, err := b.fn(addoncfg.InstallNamespace, dsThanos, clusterLabelName)
		if err != nil {
			return nil, fmt.Errorf("failed to build %s dashboards: %w", b.name, err)
		}
		dbs, err := runtimeObjectsToDashboardCRs(objs, addoncfg.InstallNamespace)
		if err != nil {
			return nil, err
		}
		result = append(result, dbs...)
	}

	customDbs, err := buildFromBuilders([]dashboardBuilderFunc{
		k8sapiserver.BuildAPIServerOverview,
		k8setcd.BuildETCDOverview,
	}, dsThanos, addoncfg.InstallNamespace)
	if err != nil {
		return nil, fmt.Errorf("failed to build custom Kubernetes dashboards: %w", err)
	}
	result = append(result, customDbs...)

	return result, nil
}

func buildMetricsInspectorPersesDashboards() ([]persesv1.PersesDashboard, error) {
	return buildFromBuilders([]dashboardBuilderFunc{
		acm.BuildACMMetricsCardinalityOverview,
		acm.BuildACMMetricsCardinalityCluster,
		acm.BuildACMMetricsCardinalityName,
		acm.BuildACMThanosBucket,
	}, dsThanos, addoncfg.InstallNamespace)
}

func buildLokiPersesDashboards() ([]persesv1.PersesDashboard, error) {
	return buildFromBuilders([]dashboardBuilderFunc{
		logging.BuildACMLogs,
	}, dsLoki, addoncfg.InstallNamespace)
}

func buildIncidentDetectionPersesDashboards() ([]persesv1.PersesDashboard, error) {
	return buildFromBuilders([]dashboardBuilderFunc{
		incident_management.BuildACMIncidentsOverview,
	}, dsThanos, addoncfg.AnalyticsNamespace)
}

func buildNamespaceRSPersesDashboards() ([]persesv1.PersesDashboard, error) {
	return buildFromBuilders([]dashboardBuilderFunc{
		rsperses.BuildNamespaceRightSizing,
	}, dsThanos, addoncfg.AnalyticsNamespace)
}

func buildVMRSPersesDashboards() ([]persesv1.PersesDashboard, error) {
	return buildFromBuilders([]dashboardBuilderFunc{
		rsperses.BuildVMOverview,
		rsperses.BuildVMOverestimation,
		rsperses.BuildVMUnderestimation,
	}, dsThanos, addoncfg.AnalyticsNamespace)
}

// buildWorkloadRSPersesDashboards returns a builder for the workload overview and
// detail dashboards. When includePods is false, the detail dashboard omits pod tables.
func buildWorkloadRSPersesDashboards(includePods bool) func() ([]persesv1.PersesDashboard, error) {
	return func() ([]persesv1.PersesDashboard, error) {
		detail := func(project, datasource, clusterLabel string) (dashboard.Builder, error) {
			return rsperses.BuildWorkloadDetailForFeatures(project, datasource, clusterLabel, includePods)
		}
		return buildFromBuilders([]dashboardBuilderFunc{
			rsperses.BuildWorkloadRightSizing,
			detail,
		}, dsThanos, addoncfg.AnalyticsNamespace)
	}
}

// buildPodRSPersesDashboards builds the pod overview and detail right-sizing dashboards.
func buildPodRSPersesDashboards() ([]persesv1.PersesDashboard, error) {
	return buildFromBuilders([]dashboardBuilderFunc{
		rsperses.BuildPodRightSizing,
		rsperses.BuildPodDetail,
	}, dsThanos, addoncfg.AnalyticsNamespace)
}

func buildVirtualizationPersesDashboards() ([]persesv1.PersesDashboard, error) {
	return buildFromBuilders([]dashboardBuilderFunc{
		projectDatasourceBuilder(virt.BuildVMInventory),
		projectDatasourceBuilder(virt.BuildVMUtilization),
		projectDatasourceBuilder(virt.BuildVMServiceLevel),
		projectDatasourceBuilder(virt.BuildVMByTimeInStatus),
		projectDatasourceBuilder(virt.BuildNodeMemoryOverview),
		projectDatasourceBuilder(virt.BuildVirtOverview),
		projectDatasourceBuilder(virt.BuildSingleClusterView),
		projectDatasourceBuilder(virt.BuildSingleVMView),
		projectDatasourceBuilder(virt.BuildTopConsumers),
	}, dsThanos, addoncfg.InstallNamespace)
}

// projectDatasourceBuilder adapts virtualization builders, which do not
// take a cluster label, to dashboardBuilderFunc.
func projectDatasourceBuilder(fn func(project, datasource string) (dashboard.Builder, error)) dashboardBuilderFunc {
	return func(project, datasource, _ string) (dashboard.Builder, error) {
		return fn(project, datasource)
	}
}
