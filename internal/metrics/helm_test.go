package metrics_test

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	configv1 "github.com/openshift/api/config/v1"
	routev1 "github.com/openshift/api/route/v1"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	monitoringv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/monitoring/v1alpha1"
	clusterinfov1beta1 "github.com/stolostron/cluster-lifecycle-api/clusterinfo/v1beta1"
	clusterlifecycleconstants "github.com/stolostron/cluster-lifecycle-api/constants"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	"github.com/stolostron/multicluster-observability-addon/internal/addon/common"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/mcoagateway"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/handlers"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/manifests"
	internalres "github.com/stolostron/multicluster-observability-addon/internal/metrics/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	meta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	kubescheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"open-cluster-management.io/addon-framework/pkg/addonfactory"
	"open-cluster-management.io/addon-framework/pkg/addonmanager/addontesting"
	"open-cluster-management.io/addon-framework/pkg/agent"
	"open-cluster-management.io/addon-framework/pkg/utils"
	addonapiv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"
)

const (
	testClusterID = "97e51387-3da1-4ae4-89e3-f29bcd42fd42"
)

type mockAODCGetter struct {
	aodc *addonapiv1beta1.AddOnDeploymentConfig
}

func (m mockAODCGetter) Get(ctx context.Context, namespace, name string) (*addonapiv1beta1.AddOnDeploymentConfig, error) {
	return m.aodc, nil
}

func TestHelmBuild_Metrics_All(t *testing.T) {
	t.Setenv("UNIT_TEST", "true")
	hubNamespace := "open-cluster-management-observability"

	verifyClusterScopedResourcesPrefix := func(t *testing.T, objects []client.Object) {
		// Ensure all ClusterRoles and ClusterRoleBindings have the 'acm-' prefix to prevent controller fights.
		clusterRoles := common.FilterResourcesByLabelSelector[*rbacv1.ClusterRole](objects, nil)
		for _, cr := range clusterRoles {
			assert.True(t, strings.HasPrefix(cr.Name, "acm-"), "ClusterRole %s is missing the 'acm-' prefix", cr.Name)
		}

		clusterRoleBindings := common.FilterResourcesByLabelSelector[*rbacv1.ClusterRoleBinding](objects, nil)
		for _, crb := range clusterRoleBindings {
			assert.True(t, strings.HasPrefix(crb.Name, "acm-"), "ClusterRoleBinding %s is missing the 'acm-' prefix", crb.Name)
			// Skip OpenShift built-in roles that we do not manage/prefix
			if crb.RoleRef.Kind == "ClusterRole" && crb.RoleRef.Name != "cluster-monitoring-view" {
				assert.True(t, strings.HasPrefix(crb.RoleRef.Name, "acm-"), "ClusterRoleBinding %s refers to a ClusterRole %s missing the 'acm-' prefix", crb.Name, crb.RoleRef.Name)
			}
		}
	}

	testCases := map[string]struct {
		PlatformMetrics       bool
		UserMetrics           bool
		COOIsInstalled        bool
		IsOCP                 bool
		IsHub                 bool
		InstallNamespace      string
		ResourceReqs          bool
		Registries            []addonapiv1beta1.ImageMirror
		NodeExporterOpts      addon.NodeExporterOptions
		AgentMissing          bool
		AlertsEnabled         bool
		ThanosOperatorEnabled bool
		GatewayRouteHost      string
		WithRawScrapeConfig   bool
		ProxyConfig           *addon.ProxyConfig
		Expects               func(*testing.T, []client.Object)
	}{
		"no metrics": {
			PlatformMetrics: false,
			UserMetrics:     false,
			IsOCP:           true,
			Expects: func(t *testing.T, objects []client.Object) {
				// 1 Namespace + 8 endpoint-monitoring-operator resources + 4 pre-delete cleanup hook resources
				assert.Len(t, objects, 13)
				deployments := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, nil)
				assert.Len(t, deployments, 1)
				assert.Equal(t, "endpoint-monitoring-operator", deployments[0].GetName())

				var hubAlertmanagerURL, enablePlatformAlertForwarding, enableUWLAlertForwarding, hubAlertmanagerCA, hubAlertmanagerCert, hubAlertmanagerAccessor string
				for _, arg := range deployments[0].Spec.Template.Spec.Containers[0].Args {
					if strings.HasPrefix(arg, "--hub-alertmanager-url=") {
						hubAlertmanagerURL = arg
					}
					if strings.HasPrefix(arg, "--hub-alertmanager-ca-secret=") {
						hubAlertmanagerCA = arg
					}
					if strings.HasPrefix(arg, "--hub-alertmanager-cert-secret=") {
						hubAlertmanagerCert = arg
					}
					if strings.HasPrefix(arg, "--hub-alertmanager-accessor-secret=") {
						hubAlertmanagerAccessor = arg
					}
					if strings.HasPrefix(arg, "--enable-platform-alert-forwarding=") {
						enablePlatformAlertForwarding = arg
					}
					if strings.HasPrefix(arg, "--enable-uwl-alert-forwarding=") {
						enableUWLAlertForwarding = arg
					}
				}
				assert.Empty(t, hubAlertmanagerURL)
				assert.Equal(t, "--hub-alertmanager-cert-secret=hub-mtls-cert-97e513873da14ae489e", hubAlertmanagerCert)
				assert.Equal(t, "--hub-alertmanager-accessor-secret=observability-alertmanager-accessor-97e513873da14ae489e", hubAlertmanagerAccessor)
				assert.Equal(t, "--hub-alertmanager-ca-secret=hub-mtls-ca-97e513873da14ae489e", hubAlertmanagerCA)
				assert.Equal(t, "--enable-platform-alert-forwarding=false", enablePlatformAlertForwarding)
				assert.Equal(t, "--enable-uwl-alert-forwarding=false", enableUWLAlertForwarding)

				sa := common.FilterResourcesByLabelSelector[*corev1.ServiceAccount](objects, nil)
				assert.Len(t, sa, 2)
				var cleanupSA *corev1.ServiceAccount
				for _, s := range sa {
					if s.GetName() == "observability-pre-delete-sa" {
						cleanupSA = s
						break
					}
				}
				require.NotNil(t, cleanupSA)
				assert.Contains(t, cleanupSA.Annotations, "addon.open-cluster-management.io/addon-pre-delete")
				assert.Contains(t, cleanupSA.Annotations, "addon.open-cluster-management.io/deletion-orphan")
				assert.Empty(t, cleanupSA.Annotations["addon.open-cluster-management.io/addon-pre-delete"])
				assert.Empty(t, cleanupSA.Annotations["addon.open-cluster-management.io/deletion-orphan"])

				cr := common.FilterResourcesByLabelSelector[*rbacv1.ClusterRole](objects, nil)
				assert.Len(t, cr, 3)
				var cleanupCR *rbacv1.ClusterRole
				for _, c := range cr {
					if strings.Contains(c.GetName(), "observability-addon-cleanup") {
						cleanupCR = c
						break
					}
				}
				require.NotNil(t, cleanupCR)
				assert.Contains(t, cleanupCR.Annotations, "addon.open-cluster-management.io/addon-pre-delete")
				assert.Contains(t, cleanupCR.Annotations, "addon.open-cluster-management.io/deletion-orphan")
				assert.Empty(t, cleanupCR.Annotations["addon.open-cluster-management.io/addon-pre-delete"])
				assert.Empty(t, cleanupCR.Annotations["addon.open-cluster-management.io/deletion-orphan"])

				crb := common.FilterResourcesByLabelSelector[*rbacv1.ClusterRoleBinding](objects, nil)
				assert.Len(t, crb, 3)
				var cleanupCRB *rbacv1.ClusterRoleBinding
				for _, b := range crb {
					if strings.Contains(b.GetName(), "observability-addon-cleanup") {
						cleanupCRB = b
						break
					}
				}
				require.NotNil(t, cleanupCRB)
				assert.Contains(t, cleanupCRB.Annotations, "addon.open-cluster-management.io/addon-pre-delete")
				assert.Contains(t, cleanupCRB.Annotations, "addon.open-cluster-management.io/deletion-orphan")
				assert.Empty(t, cleanupCRB.Annotations["addon.open-cluster-management.io/addon-pre-delete"])
				assert.Empty(t, cleanupCRB.Annotations["addon.open-cluster-management.io/deletion-orphan"])

				svc := common.FilterResourcesByLabelSelector[*corev1.Service](objects, nil)
				assert.Len(t, svc, 1)
				assert.Equal(t, "endpoint-monitoring-operator-metrics", svc[0].GetName())

				sm := common.FilterResourcesByLabelSelector[*prometheusv1.ServiceMonitor](objects, nil)
				assert.Len(t, sm, 1)
				assert.Equal(t, "endpoint-monitoring-operator-metrics", sm[0].GetName())

				job := common.FilterResourcesByLabelSelector[*batchv1.Job](objects, nil)
				require.Len(t, job, 1)
				assert.Equal(t, "observability-monitoring-cleanup", job[0].GetName())
				require.NotNil(t, job[0].Spec.TTLSecondsAfterFinished)
				assert.Equal(t, int32(180), *job[0].Spec.TTLSecondsAfterFinished)
				require.NotNil(t, job[0].Spec.ActiveDeadlineSeconds)
				assert.Equal(t, int64(300), *job[0].Spec.ActiveDeadlineSeconds)
				assert.Contains(t, job[0].Spec.Template.Spec.Tolerations, corev1.Toleration{Operator: corev1.TolerationOpExists})
				// An omitted selector is generated server-side from the Job UID and is immutable,
				// so every later apply of this manifest fails and the addon's pre-delete finalizer
				// is never released. manualSelector must accompany it or the create is rejected.
				require.NotNil(t, job[0].Spec.ManualSelector)
				assert.True(t, *job[0].Spec.ManualSelector)
				require.NotNil(t, job[0].Spec.Selector)
				assert.NotEmpty(t, job[0].Spec.Selector.MatchLabels)
				for k, v := range job[0].Spec.Selector.MatchLabels {
					assert.Equal(t, v, job[0].Spec.Template.Labels[k],
						"selector label %q must match the pod template labels", k)
				}
			},
		},
		"no metrics, is non ocp": {
			// Simulates a non-OCP cluster (e.g., AKS, EKS) where metrics collection is disabled,
			// such as when Right-Sizing is enabled.
			// endpoint-monitoring-operator must be deployed without OpenShift-specific components:
			// no kube-rbac-proxy sidecar, no OpenShift service-ca TLS secret volume, and no
			// OpenShift-specific Service/ServiceMonitor/RBAC resources.
			PlatformMetrics: false,
			UserMetrics:     false,
			IsOCP:           false,
			Expects: func(t *testing.T, objects []client.Object) {
				// 1 Namespace + 4 endpoint-monitoring-operator resources (SA, CR, CRB, Deployment)
				// + 4 pre-delete cleanup hook resources (SA, CR, CRB, Job) = 9 total.
				assert.Len(t, objects, 9)
				deployments := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, nil)
				require.Len(t, deployments, 1)
				emoDeployment := deployments[0]
				assert.Equal(t, "endpoint-monitoring-operator", emoDeployment.GetName())

				// endpoint-monitoring-operator container checks: non-OCP deployment must NOT have kube-rbac-proxy sidecar
				require.Len(t, emoDeployment.Spec.Template.Spec.Containers, 1, "non-OCP deployment must NOT have kube-rbac-proxy sidecar")
				emoContainer := emoDeployment.Spec.Template.Spec.Containers[0]
				assert.Equal(t, "endpoint-monitoring-operator", emoContainer.Name)

				// Metrics bind address must bind to 0.0.0.0:8080 directly for non-OCP
				assert.Contains(t, emoContainer.Args, "--metrics-bind-address=0.0.0.0:8080")

				// Direct metrics port must be exposed on container
				require.Len(t, emoContainer.Ports, 1)
				assert.Equal(t, int32(8080), emoContainer.Ports[0].ContainerPort)
				assert.Equal(t, "metrics", emoContainer.Ports[0].Name)

				// Ensure no OpenShift service-ca TLS volume is mounted or defined
				for _, vol := range emoDeployment.Spec.Template.Spec.Volumes {
					assert.NotEqual(t, "kube-rbac-proxy-tls", vol.Name, "kube-rbac-proxy-tls volume must not exist on non-OCP")
				}

				// No endpoint-monitoring-operator-metrics Service or ServiceMonitor on non-OCP
				services := common.FilterResourcesByLabelSelector[*corev1.Service](objects, nil)
				assert.Empty(t, services, "no metrics service should be deployed for endpoint-monitoring-operator on non-OCP")

				serviceMonitors := common.FilterResourcesByLabelSelector[*prometheusv1.ServiceMonitor](objects, nil)
				assert.Empty(t, serviceMonitors, "no metrics service monitor should be deployed for endpoint-monitoring-operator on non-OCP")

				// Ensure pre-delete cleanup job is still present
				job := common.FilterResourcesByLabelSelector[*batchv1.Job](objects, nil)
				require.Len(t, job, 1)
				assert.Equal(t, "observability-monitoring-cleanup", job[0].GetName())
			},
		},
		"platform metrics enabled but agent missing": {
			// This test case simulates the ClusterManagementAddOn deletion state where platform metrics
			// are enabled but its child PrometheusAgent custom resource is already garbage collected.
			// It ensures that the manifests render successfully (no errors) and return the 4 pre-delete
			// cleanup resources, the 8 endpoint-monitoring-operator resources, and the 3 alertmanager MTLS/accessor secrets.
			PlatformMetrics: true,
			UserMetrics:     false,
			IsOCP:           true,
			AgentMissing:    true,
			Expects: func(t *testing.T, objects []client.Object) {
				assert.Len(t, objects, 16)
				sa := common.FilterResourcesByLabelSelector[*corev1.ServiceAccount](objects, nil)
				assert.Len(t, sa, 2)
				job := common.FilterResourcesByLabelSelector[*batchv1.Job](objects, nil)
				require.Len(t, job, 1)
				assert.Equal(t, "observability-monitoring-cleanup", job[0].GetName())
				require.NotNil(t, job[0].Spec.TTLSecondsAfterFinished)
				assert.Equal(t, int32(180), *job[0].Spec.TTLSecondsAfterFinished)
				require.NotNil(t, job[0].Spec.ActiveDeadlineSeconds)
				assert.Equal(t, int64(300), *job[0].Spec.ActiveDeadlineSeconds)
				assert.Contains(t, job[0].Spec.Template.Spec.Tolerations, corev1.Toleration{Operator: corev1.TolerationOpExists})
				secrets := common.FilterResourcesByLabelSelector[*corev1.Secret](objects, nil)
				assert.Len(t, secrets, 3)
			},
		},
		"platform metrics, no coo": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  false,
			IsOCP:           true,
			Expects: func(t *testing.T, objects []client.Object) {
				// ensure the agent is created
				agent := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, agent, 1)
				assert.Equal(t, config.PlatformMetricsCollectorApp, agent[0].GetName())
				assert.NotEmpty(t, agent[0].Spec.CommonPrometheusFields.RemoteWrite[0].URL)
				assert.Contains(t, agent[0].Spec.ConfigMaps, "my-configmap")
				// ensure that scrape config is created and matches the agent
				scrapeCfgs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, scrapeCfgs, 2)
				assert.Equal(t, config.PrometheusControllerID, scrapeCfgs[0].Annotations["operator.prometheus.io/controller-id"])
				require.NotNil(t, agent[0].Spec.ScrapeConfigSelector)
				scrapeConfigsSelector, err := metav1.LabelSelectorAsSelector(agent[0].Spec.ScrapeConfigSelector)
				require.NoError(t, err)
				assert.True(t, scrapeConfigsSelector.Matches(labels.Set(scrapeCfgs[0].Labels)))
				// ensure that recording rules are created
				recordingRules := common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, recordingRules, 2)
				assert.Equal(t, "openshift-monitoring/prometheus-operator", recordingRules[0].Annotations["operator.prometheus.io/controller-id"])
				// Ensure the COO Prometheus operator is generated
				deployments := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, nil)
				var cooOperator, emoDeployment *appsv1.Deployment
				for _, dep := range deployments {
					if dep.GetName() == "prometheus-operator" {
						cooOperator = dep
					}
					if dep.GetName() == "endpoint-monitoring-operator" {
						emoDeployment = dep
					}
				}
				assert.NotNil(t, cooOperator)
				assert.NotNil(t, emoDeployment)

				// The TLS profile feedback must reach the kube-rbac-proxy sidecar args
				// on the rendered operator deployments and the agent CR.
				assertKubeRBACProxyTLSArgs(t, "prometheus-operator", cooOperator.Spec.Template.Spec.Containers)
				assertKubeRBACProxyTLSArgs(t, "endpoint-monitoring-operator", emoDeployment.Spec.Template.Spec.Containers)
				assertKubeRBACProxyTLSArgs(t, agent[0].GetName(), agent[0].Spec.Containers)

				// Verify always-required and trigger flags on the endpoint-monitoring-operator container
				var clusterNameArg, clusterIDArg string
				var hubAlertmanagerURL, hubAlertmanagerCA, hubAlertmanagerCert, hubAlertmanagerAccessor string
				var enablePlatformAlertForwarding, enableUWLAlertForwarding string
				for _, arg := range emoDeployment.Spec.Template.Spec.Containers[0].Args {
					if strings.HasPrefix(arg, "--cluster-name=") {
						clusterNameArg = arg
					}
					if strings.HasPrefix(arg, "--cluster-id=") {
						clusterIDArg = arg
					}
					if strings.HasPrefix(arg, "--hub-alertmanager-url=") {
						hubAlertmanagerURL = arg
					}
					if strings.HasPrefix(arg, "--hub-alertmanager-ca-secret=") {
						hubAlertmanagerCA = arg
					}
					if strings.HasPrefix(arg, "--hub-alertmanager-cert-secret=") {
						hubAlertmanagerCert = arg
					}
					if strings.HasPrefix(arg, "--hub-alertmanager-accessor-secret=") {
						hubAlertmanagerAccessor = arg
					}
					if strings.HasPrefix(arg, "--enable-platform-alert-forwarding=") {
						enablePlatformAlertForwarding = arg
					}
					if strings.HasPrefix(arg, "--enable-uwl-alert-forwarding=") {
						enableUWLAlertForwarding = arg
					}
				}

				// Comment explaining why each flag is needed and when:
				// 1. --cluster-name and --cluster-id: must always be present to uniquely identify the cluster.
				// 2. --hub-alertmanager-url: point to the Hub's Alertmanager. Rendered only if alert forwarding is enabled.
				// 3. --hub-alertmanager-ca-secret, --hub-alertmanager-cert-secret, and --hub-alertmanager-accessor-secret are always rendered for endpoint-monitoring-operator.
				// 4. --enable-platform-alert-forwarding and --enable-uwl-alert-forwarding: toggle actual alert forwarding.
				assert.Equal(t, "--cluster-name=cluster-1", clusterNameArg)
				assert.Equal(t, "--cluster-id="+testClusterID, clusterIDArg)
				assert.Empty(t, hubAlertmanagerURL, "hub-alertmanager-url should be absent when alert forwarding is disabled")
				assert.Equal(t, "--hub-alertmanager-cert-secret=hub-mtls-cert-97e513873da14ae489e", hubAlertmanagerCert)
				assert.Equal(t, "--hub-alertmanager-accessor-secret=observability-alertmanager-accessor-97e513873da14ae489e", hubAlertmanagerAccessor)
				assert.Equal(t, "--hub-alertmanager-ca-secret=hub-mtls-ca-97e513873da14ae489e", hubAlertmanagerCA)
				assert.Equal(t, "--enable-platform-alert-forwarding=false", enablePlatformAlertForwarding)
				assert.Equal(t, "--enable-uwl-alert-forwarding=false", enableUWLAlertForwarding)

				// Verify --cluster-name and --hub-alertmanager-ca-secret arguments are set on the observability-monitoring-cleanup Job container
				jobs := common.FilterResourcesByLabelSelector[*batchv1.Job](objects, nil)
				var cleanupJob *batchv1.Job
				for _, job := range jobs {
					if job.GetName() == "observability-monitoring-cleanup" {
						cleanupJob = job
						break
					}
				}
				assert.NotNil(t, cleanupJob)
				var jobClusterNameArg, jobHubCASecretArg string
				for _, arg := range cleanupJob.Spec.Template.Spec.Containers[0].Args {
					if strings.HasPrefix(arg, "--cluster-name=") {
						jobClusterNameArg = arg
					}
					if strings.HasPrefix(arg, "--hub-alertmanager-ca-secret=") {
						jobHubCASecretArg = arg
					}
				}
				assert.Equal(t, "--cluster-name=cluster-1", jobClusterNameArg)
				assert.Equal(t, "--hub-alertmanager-ca-secret=hub-mtls-ca-97e513873da14ae489e", jobHubCASecretArg)
				require.NotNil(t, cleanupJob.Spec.TTLSecondsAfterFinished)
				assert.Equal(t, int32(180), *cleanupJob.Spec.TTLSecondsAfterFinished)
				require.NotNil(t, cleanupJob.Spec.ActiveDeadlineSeconds)
				assert.Equal(t, int64(300), *cleanupJob.Spec.ActiveDeadlineSeconds)
				assert.Contains(t, cleanupJob.Spec.Template.Spec.Tolerations, corev1.Toleration{Operator: corev1.TolerationOpExists})
				// ensure that the number of objects is correct
				expectedCount := 46
				if len(objects) != expectedCount {
					t.Fatalf("expected %d objects, but got %d:\n%s", expectedCount, len(objects), formatObjects(objects))
				}

				// ensure the namespace has the correct labels
				ns := common.FilterResourcesByLabelSelector[*corev1.Namespace](objects, nil)
				require.Len(t, ns, 1)
				assert.Equal(t, addonfactory.AddonDefaultInstallNamespace, ns[0].Name)
				assert.Equal(t, "true", ns[0].Labels["openshift.io/cluster-monitoring"])
				assert.Empty(t, ns[0].Labels["app"])

				secrets := common.FilterResourcesByLabelSelector[*corev1.Secret](objects, nil)
				assert.Len(t, secrets, 5) // 5 secrets (mTLS to hub) + alertmananger secrets (accessor+ca+cert in platform)

				// Ensure that the original resource annotation is set
				for _, obj := range secrets {
					origin := obj.Annotations[addoncfg.AnnotationOriginalResource]
					assert.NotEmpty(t, origin, "original resource annotation should not be empty", "name", obj.Name, "annotation", origin)
				}
				configmaps := common.FilterResourcesByLabelSelector[*corev1.ConfigMap](objects, nil)
				assert.Greater(t, len(configmaps), 1)

				// Ensure that the original resource annotation is set
				for _, obj := range configmaps {
					if obj.Name == config.PrometheusCAConfigMapName || obj.Name == addoncfg.TLSProfileConfigMapName {
						// ignore configmaps directly defined in helm charts
						continue
					}
					origin := obj.Annotations[addoncfg.AnnotationOriginalResource]
					assert.NotEmpty(t, origin, "original resource annotation should not be empty", "name", obj.Name, "annotation", origin)
				}
				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"platform metrics with raw scrape configs": {
			PlatformMetrics:     true,
			UserMetrics:         false,
			COOIsInstalled:      false,
			IsOCP:               true,
			WithRawScrapeConfig: true,
			Expects: func(t *testing.T, objects []client.Object) {
				// ensure the agent is created
				agent := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, agent, 1)

				// Ensure standard scrape config is created and has standard component label
				scrapeCfgs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, scrapeCfgs, 1)
				assert.Equal(t, "platform", scrapeCfgs[0].Name)
				assert.Equal(t, "platform-metrics-collector", scrapeCfgs[0].Labels[addoncfg.ComponentK8sLabelKey])

				// Verify that the ScrapeConfig with raw resolution strategy preserves its component label as platform-metrics-collector-raw
				rawScrapeCfgs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](objects, map[string]string{
					addoncfg.ComponentK8sLabelKey: "platform-metrics-collector-raw",
				})
				assert.Len(t, rawScrapeCfgs, 1)
				assert.Equal(t, "platform- additional", rawScrapeCfgs[0].Name)
				assert.Equal(t, "platform-metrics-collector-raw", rawScrapeCfgs[0].Labels[addoncfg.ComponentK8sLabelKey])
				assert.Equal(t, "raw", rawScrapeCfgs[0].Annotations[config.RawResolutionAnnotation])

				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"platform metrics, no coo, is hub": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  false,
			IsOCP:           true,
			IsHub:           true,
			Expects: func(t *testing.T, objects []client.Object) {
				crds := common.FilterResourcesByLabelSelector[*apiextensionsv1.CustomResourceDefinition](objects, nil)
				expectedCount := 2 // prometheusagents + scrapeconfigs (ReadOnly stubs for feedback)
				if len(crds) != expectedCount {
					t.Fatalf("expected %d objects, but got %d", expectedCount, len(crds))
				}
				// ensure that the number of objects is correct
				expectedCount = 46
				if len(objects) != expectedCount {
					t.Fatalf("expected %d objects, but got %d:\n%s", expectedCount, len(objects), formatObjects(objects))
				}
				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"platform metrics, coo is installed": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  true,
			IsOCP:           true,
			Expects: func(t *testing.T, objects []client.Object) {
				// ensure the agent is created and gets the label expected by the OLM installed COO operator
				agent := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, agent, 1)
				assert.Equal(t, "observability-operator", agent[0].Labels["app.kubernetes.io/managed-by"])
				assert.Empty(t, agent[0].Annotations["operator.prometheus.io/controller-id"])
				// ensure that the number of objects is correct
				expectedCount := 38
				if len(objects) != expectedCount {
					t.Fatalf("expected %d objects, but got %d:\n%s", expectedCount, len(objects), formatObjects(objects))
				}
				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"user workload metrics": {
			PlatformMetrics: false,
			UserMetrics:     true,
			IsOCP:           true,
			Expects: func(t *testing.T, objects []client.Object) {
				// ensure the agent is created
				agent := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](objects, config.UserWorkloadPrometheusMatchLabels)
				assert.Len(t, agent, 1)
				assert.Equal(t, config.UserWorkloadMetricsCollectorApp, agent[0].GetName())
				assert.NotEmpty(t, agent[0].Spec.CommonPrometheusFields.RemoteWrite[0].URL)
				// ensure that scrape config is created and matches the agent
				scrapeCfgs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](objects, config.UserWorkloadPrometheusMatchLabels)
				assert.Len(t, scrapeCfgs, 2)
				assert.Equal(t, config.PrometheusControllerID, scrapeCfgs[0].Annotations["operator.prometheus.io/controller-id"])
				require.NotNil(t, agent[0].Spec.ScrapeConfigSelector)
				scrapeConfigsSelector, err := metav1.LabelSelectorAsSelector(agent[0].Spec.ScrapeConfigSelector)
				require.NoError(t, err)
				assert.True(t, scrapeConfigsSelector.Matches(labels.Set(scrapeCfgs[0].Labels)))
				// ensure that recording rules are created
				recordingRules := common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](objects, config.UserWorkloadPrometheusMatchLabels)
				assert.Len(t, recordingRules, 2)
				assert.Equal(t, "openshift-user-workload-monitoring/prometheus-operator", recordingRules[0].Annotations["operator.prometheus.io/controller-id"])
				// ensure that COO recording rules are created
				cooRecordingRules := common.FilterResourcesByLabelSelector[*cooprometheusv1.PrometheusRule](objects, config.UserWorkloadPrometheusMatchLabels)
				assert.Len(t, cooRecordingRules, 2)
				assert.Empty(t, cooRecordingRules[0].Annotations["operator.prometheus.io/controller-id"])
				expectedCount := 48
				if len(objects) != expectedCount {
					t.Fatalf("expected %d objects, but got %d:\n%s", expectedCount, len(objects), formatObjects(objects))
				}

				assert.Len(t, common.FilterResourcesByLabelSelector[*corev1.Secret](objects, nil), 5) // 2 secrets (mTLS to hub) + alertmananger secrets (accessor+ca+cert in uwl)
				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"user workload, coo is installed": {
			PlatformMetrics: false,
			UserMetrics:     true,
			COOIsInstalled:  true,
			IsOCP:           true,
			Expects: func(t *testing.T, objects []client.Object) {
				// ensure the agent is created and gets the label expected by the OLM installed COO operator
				agent := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](objects, config.UserWorkloadPrometheusMatchLabels)
				assert.Len(t, agent, 1)
				assert.Equal(t, "observability-operator", agent[0].Labels["app.kubernetes.io/managed-by"])
				assert.Empty(t, agent[0].Annotations["operator.prometheus.io/controller-id"])

				crds := common.FilterResourcesByLabelSelector[*apiextensionsv1.CustomResourceDefinition](objects, nil)
				assert.Len(t, crds, 2) // prometheusagents + scrapeconfigs (ReadOnly stubs, always present when metrics enabled)

				// ensure that the number of objects is correct
				expectedCount := 40
				if len(objects) != expectedCount {
					t.Fatalf("expected %d objects, but got %d:\n%s", expectedCount, len(objects), formatObjects(objects))
				}
				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"is non ocp": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  false,
			IsOCP:           false,
			Expects: func(t *testing.T, objects []client.Object) {
				// ensure the agent is created
				agent := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, agent, 1)
				assert.Equal(t, config.PlatformMetricsCollectorApp, agent[0].GetName())
				assert.NotEmpty(t, agent[0].Spec.CommonPrometheusFields.RemoteWrite[0].URL)

				matchLabels := map[string]string{
					"app.kubernetes.io/name": "prometheus-operator",
				}

				// Ensure the ServiceMonitor is configured for HTTP
				sms := common.FilterResourcesByLabelSelector[*cooprometheusv1.ServiceMonitor](objects, matchLabels)
				assert.Len(t, sms, 1)
				operatorSM := sms[0]
				assert.NotNil(t, operatorSM.Spec.Endpoints[0].Scheme)
				assert.Equal(t, cooprometheusv1.Scheme("http"), *operatorSM.Spec.Endpoints[0].Scheme)
				assert.Nil(t, operatorSM.Spec.Endpoints[0].TLSConfig)

				// Ensure the platform-metrics-collector ServiceMonitor is also configured for HTTP
				platformSMs := common.FilterResourcesByLabelSelector[*cooprometheusv1.ServiceMonitor](objects, map[string]string{
					"app.kubernetes.io/component": "platform-metrics-collector",
				})
				assert.Len(t, platformSMs, 1)
				platformSM := platformSMs[0]
				assert.NotNil(t, platformSM.Spec.Endpoints[0].Scheme)
				assert.Equal(t, cooprometheusv1.Scheme("http"), *platformSM.Spec.Endpoints[0].Scheme)
				assert.Nil(t, platformSM.Spec.Endpoints[0].TLSConfig)

				// Ensure the Service is targeting the correct port
				svcs := common.FilterResourcesByLabelSelector[*corev1.Service](objects, matchLabels)
				assert.Len(t, svcs, 1)
				operatorSvc := svcs[0]
				metricsPort := findServicePortByName(operatorSvc.Spec.Ports, "metrics")
				require.NotNil(t, metricsPort, "metrics port not found in operator service")
				assert.Equal(t, "metrics", metricsPort.TargetPort.StrVal)
				assert.Equal(t, int32(8080), metricsPort.Port)

				// Ensure the Deployment has the correct ports and no sidecar
				deps := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, matchLabels)
				assert.Len(t, deps, 1)
				operatorDep := deps[0]

				// Check for metrics port on the main container
				metricsPortFound := false
				for _, port := range operatorDep.Spec.Template.Spec.Containers[0].Ports {
					if port.ContainerPort == 8080 && port.Name == "metrics" {
						metricsPortFound = true
						break
					}
				}
				assert.True(t, metricsPortFound, "Metrics port 8080 not found on operator container")
				// Check that kube-rbac-proxy sidecar is NOT present
				sidecarFound := false
				for _, c := range operatorDep.Spec.Template.Spec.Containers {
					if c.Name == "kube-rbac-proxy" {
						sidecarFound = true
						break
					}
				}
				assert.False(t, sidecarFound, "kube-rbac-proxy sidecar should not be present")

				// Check that prometheus-operator has kubelet-endpointslice args
				var operatorContainer *corev1.Container
				for i := range operatorDep.Spec.Template.Spec.Containers {
					if operatorDep.Spec.Template.Spec.Containers[i].Name == "prometheus-operator" {
						operatorContainer = &operatorDep.Spec.Template.Spec.Containers[i]
						break
					}
				}
				require.NotNil(t, operatorContainer, "prometheus-operator container not found")
				assert.Contains(t, operatorContainer.Args, "--kubelet-endpointslice=true", "prometheus-operator should have --kubelet-endpointslice=true")

				// Ensure kube-state-metrics deployment has the resources flag
				ksmMatchLabels := map[string]string{
					"app.kubernetes.io/name": "kube-state-metrics",
				}
				ksmDeps := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, ksmMatchLabels)
				require.Len(t, ksmDeps, 1)
				resourcesFlagFound := false
				var ksmContainer *corev1.Container
				for i := range ksmDeps[0].Spec.Template.Spec.Containers {
					if ksmDeps[0].Spec.Template.Spec.Containers[i].Name == "kube-state-metrics" {
						ksmContainer = &ksmDeps[0].Spec.Template.Spec.Containers[i]
						break
					}
				}
				require.NotNil(t, ksmContainer, "kube-state-metrics container not found")
				for _, arg := range ksmContainer.Args {
					if strings.HasPrefix(arg, "--resources=") {
						resourcesFlagFound = true
						// Assert the exact string of collected resources
						assert.Equal(t, "--resources=certificatesigningrequests,configmaps,cronjobs,daemonsets,deployments,endpointslices,horizontalpodautoscalers,ingresses,jobs,leases,limitranges,mutatingwebhookconfigurations,namespaces,networkpolicies,nodes,persistentvolumeclaims,persistentvolumes,poddisruptionbudgets,pods,replicasets,replicationcontrollers,resourcequotas,services,statefulsets,storageclasses,validatingwebhookconfigurations,volumeattachments", arg)
						break
					}
				}
				assert.True(t, resourcesFlagFound, "kube-state-metrics should have --resources flag configured")

				// Ensure the Prometheus resource has the correct secrets
				proms := common.FilterResourcesByLabelSelector[*cooprometheusv1.Prometheus](objects, nil)
				assert.Len(t, proms, 1)
				trimmedID := config.GetTrimmedClusterID(testClusterID)
				assert.Contains(t, proms[0].Spec.Secrets, config.GetHubMtlsCASecretName(trimmedID))
				assert.Contains(t, proms[0].Spec.Secrets, config.GetHubMtlsCertSecretName(trimmedID))
				assert.Contains(t, proms[0].Spec.Secrets, config.GetAlertmanagerAccessorSecretName(trimmedID))

				// Assert that externalLabels is not rendered when alert forwarding is disabled
				assert.Empty(t, proms[0].Spec.ExternalLabels)

				verifyClusterScopedResourcesPrefix(t, objects)

				// ensure that the number of objects is correct (no ocm-tls-profile ConfigMap on non-OCP)
				expectedCount := 76
				if len(objects) != expectedCount {
					t.Fatalf("expected %d objects, but got %d:\n%s", expectedCount, len(objects), formatObjects(objects))
				}
			},
		},
		"is non ocp with alert forwarding": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  false,
			IsOCP:           false,
			AlertsEnabled:   true,
			Expects: func(t *testing.T, objects []client.Object) {
				proms := common.FilterResourcesByLabelSelector[*cooprometheusv1.Prometheus](objects, nil)
				assert.Len(t, proms, 1)

				// Assert that externalLabels is rendered with correct values when alert forwarding is enabled
				assert.NotEmpty(t, proms[0].Spec.ExternalLabels)
				assert.Equal(t, testClusterID, proms[0].Spec.ExternalLabels["managed_cluster"])
				assert.Equal(t, "cluster-1", proms[0].Spec.ExternalLabels["managed_cluster_name"])

				deployments := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, nil)
				var emoDeployment *appsv1.Deployment
				for _, dep := range deployments {
					if dep.GetName() == "endpoint-monitoring-operator" {
						emoDeployment = dep
						break
					}
				}
				require.NotNil(t, emoDeployment)

				var hubAlertmanagerURL string
				var enablePlatformAlertForwarding, enableUWLAlertForwarding string
				for _, arg := range emoDeployment.Spec.Template.Spec.Containers[0].Args {
					if strings.HasPrefix(arg, "--hub-alertmanager-url=") {
						hubAlertmanagerURL = arg
					}
					if strings.HasPrefix(arg, "--enable-platform-alert-forwarding=") {
						enablePlatformAlertForwarding = arg
					}
					if strings.HasPrefix(arg, "--enable-uwl-alert-forwarding=") {
						enableUWLAlertForwarding = arg
					}
				}

				assert.Equal(t, "--hub-alertmanager-url=https://remote-write.example.com/api/alertmanager/v2/default", hubAlertmanagerURL)
				assert.Equal(t, "--enable-platform-alert-forwarding=true", enablePlatformAlertForwarding)
				assert.Equal(t, "--enable-uwl-alert-forwarding=false", enableUWLAlertForwarding)
			},
		},
		"is ocp with alert forwarding via mcoa-gateway": {
			// When the MCOA gateway is in front of Alertmanager, Prometheus in
			// openshift-monitoring is pointed at the gateway (not the hub
			// Alertmanager directly) via endpoint-monitoring-operator's
			// additional-alertmanager-config args, and authenticates with the
			// gateway's own mTLS client cert instead of the bearer-token
			// accessor secret.
			PlatformMetrics:       true,
			UserMetrics:           false,
			IsOCP:                 true,
			AlertsEnabled:         true,
			ThanosOperatorEnabled: true,
			GatewayRouteHost:      "mcoa-gateway.example.com",
			Expects: func(t *testing.T, objects []client.Object) {
				deployments := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, nil)
				var emoDeployment *appsv1.Deployment
				for _, dep := range deployments {
					if dep.GetName() == "endpoint-monitoring-operator" {
						emoDeployment = dep
						break
					}
				}
				require.NotNil(t, emoDeployment)

				var hubAlertmanagerURL, hubAlertmanagerCert, hubAlertmanagerCA string
				for _, arg := range emoDeployment.Spec.Template.Spec.Containers[0].Args {
					switch {
					case strings.HasPrefix(arg, "--hub-alertmanager-url="):
						hubAlertmanagerURL = arg
					case strings.HasPrefix(arg, "--hub-alertmanager-cert-secret="):
						hubAlertmanagerCert = arg
					case strings.HasPrefix(arg, "--hub-alertmanager-ca-secret="):
						hubAlertmanagerCA = arg
					}
				}

				assert.Equal(t, "--hub-alertmanager-url=https://mcoa-gateway.example.com/api/alertmanager/v2", hubAlertmanagerURL)
				assert.Equal(t, "--hub-alertmanager-cert-secret=mcoa-gateway-tls", hubAlertmanagerCert)
				assert.Equal(t, "--hub-alertmanager-ca-secret=mcoa-gateway-tls", hubAlertmanagerCA)
			},
		},
		"node exporter custom ports": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  false,
			IsOCP:           false,
			NodeExporterOpts: addon.NodeExporterOptions{
				HostPort:     29100,
				InternalPort: 29101,
			},
			Expects: func(t *testing.T, objects []client.Object) {
				matchLabels := map[string]string{
					"app.kubernetes.io/name": "node-exporter",
				}
				dss := common.FilterResourcesByLabelSelector[*appsv1.DaemonSet](objects, matchLabels)
				assert.Len(t, dss, 1)
				ds := dss[0]

				// Check ports in the container args
				var nodeExporterContainer *corev1.Container
				for i := range ds.Spec.Template.Spec.Containers {
					if ds.Spec.Template.Spec.Containers[i].Name == "node-exporter" {
						nodeExporterContainer = &ds.Spec.Template.Spec.Containers[i]
						break
					}
				}
				require.NotNil(t, nodeExporterContainer, "node-exporter container not found")
				assert.Contains(t, nodeExporterContainer.Args, "--web.listen-address=127.0.0.1:29101")

				var rbacProxyContainer *corev1.Container
				for i := range ds.Spec.Template.Spec.Containers {
					if ds.Spec.Template.Spec.Containers[i].Name == "kube-rbac-proxy" {
						rbacProxyContainer = &ds.Spec.Template.Spec.Containers[i]
						break
					}
				}
				require.NotNil(t, rbacProxyContainer, "kube-rbac-proxy container not found")
				assert.Contains(t, rbacProxyContainer.Args, "--secure-listen-address=$(IP):29100")
				assert.Contains(t, rbacProxyContainer.Args, "--upstream=http://127.0.0.1:29101/")

				// Check container ports
				rbacProxyPort := findContainerPortByName(rbacProxyContainer.Ports, "https")
				require.NotNil(t, rbacProxyPort, "https port not found in kube-rbac-proxy container")
				assert.Equal(t, int32(29100), rbacProxyPort.ContainerPort)

				// Check Service port
				svcs := common.FilterResourcesByLabelSelector[*corev1.Service](objects, matchLabels)
				require.Len(t, svcs, 1)
				nodeExporterPort := findServicePortByName(svcs[0].Spec.Ports, "https")
				require.NotNil(t, nodeExporterPort, "https port not found in node-exporter service")
				assert.Equal(t, int32(29100), nodeExporterPort.Port)
				assert.Equal(t, "https", nodeExporterPort.TargetPort.StrVal)

				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"custom namespace": {
			PlatformMetrics:  true,
			UserMetrics:      false,
			COOIsInstalled:   false,
			IsOCP:            false,
			InstallNamespace: "custom",
			Expects: func(t *testing.T, objects []client.Object) {
				// ensure the namespace is created
				ns := common.FilterResourcesByLabelSelector[*corev1.Namespace](objects, nil)
				require.Len(t, ns, 1)
				assert.Equal(t, "custom", ns[0].Name)
				assert.Equal(t, "true", ns[0].Labels["openshift.io/cluster-monitoring"])
				// For custom namespaces, chart labels SHOULD be present
				assert.Equal(t, "metrics", ns[0].Labels["app"])

				// ensure that the number of objects is correct (no ocm-tls-profile ConfigMap on non-OCP)
				expectedCount := 76
				if len(objects) != expectedCount {
					t.Fatalf("expected %d objects, but got %d:\n%s", expectedCount, len(objects), formatObjects(objects))
				}
				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"non-ocp with proxy config renders alertmanager proxy settings": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  false,
			IsOCP:           false,
			ProxyConfig: &addon.ProxyConfig{
				HTTPSProxy: func() *url.URL {
					u, _ := url.Parse("https://secure-proxy.example.com:8443")
					return u
				}(),
				NoProxy: "*.example.com",
			},
			Expects: func(t *testing.T, objects []client.Object) {
				secrets := common.FilterResourcesByLabelSelector[*corev1.Secret](objects, nil)
				var alertmanagerSecret *corev1.Secret
				for _, s := range secrets {
					if s.GetName() == "prometheus-alertmanager" {
						alertmanagerSecret = s
						break
					}
				}
				require.NotNil(t, alertmanagerSecret, "prometheus-alertmanager secret not found")
				data, ok := alertmanagerSecret.Data["alertmanager.yaml"]
				if !ok {
					data = []byte(alertmanagerSecret.StringData["alertmanager.yaml"])
				}
				yamlStr := string(data)
				assert.Contains(t, yamlStr, `proxy_url: "https://secure-proxy.example.com:8443"`)
				assert.Contains(t, yamlStr, `no_proxy: "*.example.com"`)

				// Verify the alertmanager.yaml is valid YAML and parses correctly (validating that reserved alias tokens like leading * in no_proxy are quoted)
				var parsed []map[string]any
				require.NoError(t, yaml.Unmarshal(data, &parsed), "failed to parse alertmanager.yaml as valid YAML")
				require.NotEmpty(t, parsed)
				assert.Equal(t, "https://secure-proxy.example.com:8443", parsed[0]["proxy_url"])
				assert.Equal(t, "*.example.com", parsed[0]["no_proxy"])
			},
		},
		"resource requests and limits": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  false,
			IsOCP:           true,
			ResourceReqs:    true,
			Expects: func(t *testing.T, objects []client.Object) {
				// Verify prometheus agent has the correct resource requirements
				agent := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, agent, 1)

				expectedPrometheusResources := corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("200m"),
						corev1.ResourceMemory: resource.MustParse("256Mi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("100m"),
						corev1.ResourceMemory: resource.MustParse("128Mi"),
					},
				}
				assert.Equal(t, expectedPrometheusResources, agent[0].Spec.Resources)

				// Verify prometheus-operator deployment has the correct resource requirements
				operatorMatchLabels := map[string]string{
					"app.kubernetes.io/name": "prometheus-operator",
				}
				deployments := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, operatorMatchLabels)
				assert.Len(t, deployments, 1, "Should find exactly one prometheus-operator deployment")

				expectedOperatorResources := corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("150m"),
						corev1.ResourceMemory: resource.MustParse("192Mi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("75m"),
						corev1.ResourceMemory: resource.MustParse("96Mi"),
					},
				}
				// Find the prometheus-operator container in the deployment
				var operatorContainer *corev1.Container
				for i := range deployments[0].Spec.Template.Spec.Containers {
					if deployments[0].Spec.Template.Spec.Containers[i].Name == "prometheus-operator" {
						operatorContainer = &deployments[0].Spec.Template.Spec.Containers[i]
						break
					}
				}
				assert.NotNil(t, operatorContainer, "prometheus-operator container not found")
				assert.Equal(t, expectedOperatorResources, operatorContainer.Resources)
				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
		"image registry overrides": {
			PlatformMetrics: true,
			UserMetrics:     false,
			COOIsInstalled:  false,
			IsOCP:           true,
			Registries: []addonapiv1beta1.ImageMirror{
				{
					Source: "quay.io/prometheus/obo-operator",
					Mirror: "my-registry.com/prometheus/obo-operator",
				},
				{
					Source: "quay.io/kube/rbac-proxy",
					Mirror: "my-registry.com/kube/rbac-proxy",
				},
			},
			Expects: func(t *testing.T, objects []client.Object) {
				// Check Prometheus Agent image
				agent := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](objects, config.PlatformPrometheusMatchLabels)
				assert.Len(t, agent, 1)
				assert.Equal(t, "my-registry.com/kube/rbac-proxy", agent[0].Spec.Containers[0].Image)

				// Check COO Operator image
				deployments := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, nil)
				var cooOperator *appsv1.Deployment
				for _, dep := range deployments {
					if dep.GetName() == "prometheus-operator" {
						cooOperator = dep
						break
					}
				}
				assert.NotNil(t, cooOperator)
				assert.Equal(t, "my-registry.com/prometheus/obo-operator", cooOperator.Spec.Template.Spec.Containers[0].Image)
				verifyClusterScopedResourcesPrefix(t, objects)
			},
		},
	}

	scheme := runtime.NewScheme()
	assert.NoError(t, kubescheme.AddToScheme(scheme))
	assert.NoError(t, batchv1.AddToScheme(scheme))
	assert.NoError(t, configv1.AddToScheme(scheme))
	assert.NoError(t, cooprometheusv1alpha1.AddToScheme(scheme))
	assert.NoError(t, monitoringv1alpha1.AddToScheme(scheme))
	assert.NoError(t, prometheusv1.AddToScheme(scheme))
	assert.NoError(t, cooprometheusv1.AddToScheme(scheme))
	assert.NoError(t, clusterv1.Install(scheme))
	assert.NoError(t, addonapiv1beta1.Install(scheme))
	assert.NoError(t, workv1.Install(scheme))
	assert.NoError(t, routev1.AddToScheme(scheme))

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			// Add platform resources
			defaultAgentResources := []client.Object{}
			platformScrapeConfig := &cooprometheusv1alpha1.ScrapeConfig{
				Kind:       cooprometheusv1alpha1.ScrapeConfigsKind,
				APIVersion: cooprometheusv1alpha1.SchemeGroupVersion.Identifier(),
				Name:       "platform",
				Namespace:  hubNamespace,
				Labels:     config.PlatformPrometheusMatchLabels,
				Spec:       cooprometheusv1alpha1.ScrapeConfigSpec{},
			}
			platformScrapeConfigAdditional := platformScrapeConfig.DeepCopy() // Checks that the helm loop is well set
			platformScrapeConfigAdditional.Name = platformScrapeConfigAdditional.Name + "- additional"
			if tc.WithRawScrapeConfig {
				platformScrapeConfigAdditional.Annotations = map[string]string{
					config.RawResolutionAnnotation: config.RawResolutionValue,
				}
			}
			defaultAgentResources = append(defaultAgentResources, platformScrapeConfig, platformScrapeConfigAdditional)
			platformRules := &prometheusv1.PrometheusRule{
				Kind:       prometheusv1.PrometheusRuleKind,
				APIVersion: prometheusv1.SchemeGroupVersion.Identifier(),
				Name:       "platform",
				Namespace:  hubNamespace,
				Labels:     config.PlatformPrometheusMatchLabels,
				Spec:       prometheusv1.PrometheusRuleSpec{},
			}
			platformRulesAdditional := platformRules.DeepCopy() // Checks that the helm loop is well set
			platformRulesAdditional.Name = platformRulesAdditional.Name + "-additional"
			defaultAgentResources = append(defaultAgentResources, platformRules, platformRulesAdditional)

			// Add a configmap to the default agent resources
			cm := &corev1.ConfigMap{
				Kind:       "ConfigMap",
				APIVersion: "v1",
				Name:       "my-configmap",
				Namespace:  hubNamespace,
				Data: map[string]string{
					"key": "value",
				},
			}
			defaultAgentResources = append(defaultAgentResources, cm)

			// add a cluster id
			clusterVersion := &configv1.ClusterVersion{
				Name: "version",
				Spec: configv1.ClusterVersionSpec{
					ClusterID: configv1.ClusterID(testClusterID),
				},
			}

			defaultAgentResources = append(defaultAgentResources, clusterVersion)

			// Add user workload resources
			configReferences := []addonapiv1beta1.ConfigReference{}
			for _, obj := range defaultAgentResources {
				configReferences = append(configReferences, newConfigReference(obj))
			}

			clientObjects := []client.Object{}
			clientObjects = append(clientObjects, defaultAgentResources...)

			// Add uwl scrape configs
			uwlScrapeConfig := platformScrapeConfig.DeepCopy()
			uwlScrapeConfig.Name = "uwl-scrape-config"
			uwlScrapeConfig.Labels = config.UserWorkloadPrometheusMatchLabels
			uwlScrapeConfigAdditional := uwlScrapeConfig.DeepCopy() // Checks that the helm loop is well set
			uwlScrapeConfigAdditional.Name = "uwl-scrape-config-additional"
			configReferences = append(configReferences, newConfigReference(uwlScrapeConfig), newConfigReference(uwlScrapeConfigAdditional))
			clientObjects = append(clientObjects, uwlScrapeConfig, uwlScrapeConfigAdditional)

			// Add uwl rules
			uwlRules := platformRules.DeepCopy()
			uwlRules.Name = "uwl-rules"
			uwlRules.Labels = config.UserWorkloadPrometheusMatchLabels
			uwlRulesAdditional := uwlRules.DeepCopy()
			uwlRulesAdditional.Name = "uwl-rules-additional"
			uwlRulesAdditional.Annotations = map[string]string{config.TargetNamespaceAnnotation: "target-namespace"}
			configReferences = append(configReferences, newConfigReference(uwlRules), newConfigReference(uwlRulesAdditional))
			clientObjects = append(clientObjects, uwlRules, uwlRulesAdditional)

			// Add uwl COO rules (monitoring.rhobs)
			uwlCooRule := &cooprometheusv1.PrometheusRule{
				Kind:       cooprometheusv1.PrometheusRuleKind,
				APIVersion: cooprometheusv1.SchemeGroupVersion.Identifier(),
				Name:       "uwl-coo-rules",
				Namespace:  hubNamespace,
				Labels:     config.UserWorkloadPrometheusMatchLabels,
				Spec:       cooprometheusv1.PrometheusRuleSpec{},
			}
			uwlCooRuleAdditional := uwlCooRule.DeepCopy()
			uwlCooRuleAdditional.Name = "uwl-coo-rules-additional"
			configReferences = append(configReferences, newConfigReference(uwlCooRule), newConfigReference(uwlCooRuleAdditional))
			clientObjects = append(clientObjects, uwlCooRule, uwlCooRuleAdditional)

			// Add secrets needed for the agent connection to the hub
			clientObjects = append(clientObjects, newSecret(config.HubCASecretName, hubNamespace))
			clientObjects = append(clientObjects, newSecret(config.ClientCertSecretName, hubNamespace))

			// Add alermanager secrets
			clientObjects = append(clientObjects, newSecret(config.AlertmanagerAccessorSecretName, hubNamespace))

			// Add the MCOA gateway Route and client certificate when thanos-operator alert/metrics
			// forwarding is under test
			if tc.ThanosOperatorEnabled && tc.GatewayRouteHost != "" {
				clientObjects = append(clientObjects, &routev1.Route{
					Name:      "mcoa-observatorium-api",
					Namespace: hubNamespace,
					Spec: routev1.RouteSpec{
						Host: tc.GatewayRouteHost,
					},
				})
				clientObjects = append(clientObjects, newSecret(mcoagateway.DefaultCollectionMTLSSecretName, "cluster-1"))
			}

			// Setup a managed cluster
			managedCluster := addontesting.NewManagedCluster("cluster-1")
			managedCluster.Labels = map[string]string{
				addoncfg.ManagedClusterLabelClusterID: testClusterID,
			}
			if tc.IsOCP {
				managedCluster.Labels[clusterinfov1beta1.LabelKubeVendor] = string(clusterinfov1beta1.KubeVendorOpenShift)
				managedCluster.Labels[clusterinfov1beta1.OCPVersionMajor] = "5"
			}
			if tc.IsHub {
				managedCluster.Labels[clusterlifecycleconstants.SelfManagedClusterLabelKey] = "true"
			}
			clientObjects = append(clientObjects, managedCluster)

			// Setup the ClusterManagementAddon (needed to generate default resources)
			cmao := newCMOA()
			clientObjects = append(clientObjects, cmao)

			// Add addonDeploymentConfig
			aodc := newAddonDeploymentConfig()
			if tc.InstallNamespace != "" {
				aodc.Spec.AgentInstallNamespace = tc.InstallNamespace
			}

			if len(tc.Registries) > 0 {
				aodc.Spec.Registries = tc.Registries
			}

			if tc.ResourceReqs {
				prometheusContainerID := "statefulsets:" + config.PlatformMetricsCollectorApp + ":prometheus"
				operatorContainerID := "deployments:prometheus-operator:prometheus-operator"
				aodc.Spec.ResourceRequirements = []addonapiv1beta1.ContainerResourceRequirements{
					{
						ContainerID: prometheusContainerID,
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("200m"),
								corev1.ResourceMemory: resource.MustParse("256Mi"),
							},
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("100m"),
								corev1.ResourceMemory: resource.MustParse("128Mi"),
							},
						},
					},
					{
						ContainerID: operatorContainerID,
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("150m"),
								corev1.ResourceMemory: resource.MustParse("192Mi"),
							},
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("75m"),
								corev1.ResourceMemory: resource.MustParse("96Mi"),
							},
						},
					},
				}
			}

			clientObjects = append(clientObjects, aodc)
			configReferences = append(configReferences, newConfigReference(aodc))

			// Images overrides configMap
			imagesCM := &corev1.ConfigMap{
				Name:      config.ImagesConfigMapObjKey.Name,
				Namespace: config.ImagesConfigMapObjKey.Namespace,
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
			clientObjects = append(clientObjects, imagesCM)
			clientObjects = append(clientObjects, newManifestWork("cluster-1"))
			if tc.COOIsInstalled {
				managedCluster.Status.ClusterClaims = []clusterv1.ManagedClusterClaim{
					{Name: addoncfg.CooStatusClaimName, Value: "external"},
				}
			}

			// Setup the fake k8s client
			client := fakeclient.NewClientBuilder().
				WithInterceptorFuncs(ensureGVKIsSet(scheme)).
				WithScheme(scheme).
				WithObjects(clientObjects...).
				Build()

			// Setup the fake addon client
			getter := mockAODCGetter{aodc}
			addonConfigValuesFn := addonfactory.GetAddOnDeploymentConfigValues(
				getter,
				addonfactory.ToAddOnCustomizedVariableValues,
				addonfactory.ToAddOnResourceRequirementsValues,
			)

			// generate default agent resources
			images, err := config.GetImageOverrides(context.Background(), client, tc.Registries, nil, klog.Background())
			require.NoError(t, err)

			addonOpts := newAddonOptions(true, true)
			addonOpts.Registries = tc.Registries

			defaultStack := internalres.DefaultStackResources{
				Client:             client,
				CMAO:               cmao,
				AddonOptions:       addonOpts,
				Logger:             klog.Background(),
				KubeRBACProxyImage: images.KubeRBACProxy,
				PrometheusImage:    images.Prometheus,
			}

			dc, err := defaultStack.Reconcile(context.Background())
			require.NoError(t, err)
			err = common.EnsureAddonConfig(context.Background(), klog.Background(), client, dc)
			require.NoError(t, err)

			promAgents := cooprometheusv1alpha1.PrometheusAgentList{}
			err = client.List(context.Background(), &promAgents)
			require.NoError(t, err)
			require.Len(t, promAgents.Items, 2)
			// Update the prometheus agents to reference the configmap
			for i := range promAgents.Items {
				promAgents.Items[i].Spec.ConfigMaps = append(promAgents.Items[i].Spec.ConfigMaps, "my-configmap")
				err = client.Update(context.Background(), &promAgents.Items[i])
				require.NoError(t, err)
			}

			// Get updated agents for config references (they have proper GVK after update)
			updatedPromAgents := cooprometheusv1alpha1.PrometheusAgentList{}
			err = client.List(context.Background(), &updatedPromAgents)
			require.NoError(t, err)

			if !tc.AgentMissing {
				configReferences = append(configReferences, newConfigReference(&updatedPromAgents.Items[0]), newConfigReference(&updatedPromAgents.Items[1]))
			}

			// Register the addon for the managed cluster
			managedClusterAddOn := addontesting.NewAddon("test", "cluster-1")
			managedClusterAddOn.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{}
			managedClusterAddOn.Status.ConfigReferences = append(managedClusterAddOn.Status.ConfigReferences, configReferences...)

			// Wire everything together to a fake addon instance
			agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.MetricsChartDir).
				WithGetValuesFuncs(addonConfigValuesFn, fakeGetValues(client, tc.PlatformMetrics, tc.UserMetrics, tc.InstallNamespace, aodc.Spec.ResourceRequirements, tc.Registries, tc.NodeExporterOpts, tc.AlertsEnabled, tc.ThanosOperatorEnabled, tc.ProxyConfig)).
				WithAgentRegistrationOption(&agent.RegistrationOption{}).
				WithAgentInstallNamespace(
					// Set agent install namespace from addon deployment config if it exists
					utils.AgentInstallNamespaceFromDeploymentConfigFunc(
						getter,
					),
				).
				WithScheme(scheme).
				BuildHelmAgentAddon()
			if err != nil {
				klog.Fatalf("failed to build agent %v", err)
			}

			// Render manifests and return them as k8s runtime objects
			objects, err := agentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
			require.NoError(t, err)
			clientObjs := runtimeToClientObjects(t, objects)

			tc.Expects(t, clientObjs)

			// Check common properties of the objects
			for _, obj := range objects {
				accessor, err := meta.Accessor(obj)
				require.NoError(t, err)

				if !tc.IsOCP {
					assert.NotEqual(t, "monitoring.coreos.com", obj.GetObjectKind().GroupVersionKind().Group, "Should not deploy monitoring.coreos.com resource on non-OCP: %s/%s", obj.GetObjectKind().GroupVersionKind(), accessor.GetName())
				}

				if obj.GetObjectKind().GroupVersionKind().Kind == "Namespace" {
					if accessor.GetName() == "open-cluster-management-agent-addon" {
						assert.Contains(t, accessor.GetAnnotations(), "addon.open-cluster-management.io/deletion-orphan", "default namespace must contain the deletion-orphan annotation")
					} else {
						assert.NotContains(t, accessor.GetAnnotations(), "addon.open-cluster-management.io/deletion-orphan", "custom namespace must not contain the deletion-orphan annotation")
					}
				}

				// if not a global object, check namespace
				// secrets are possible to install in multiple namespaces (such as openshift-monitoring)
				// and are therefore also ignored.
				if !slices.Contains([]string{"ClusterRole", "ClusterRoleBinding", "CustomResourceDefinition", "Secret", "Namespace"}, obj.GetObjectKind().GroupVersionKind().Kind) {
					if obj.GetObjectKind().GroupVersionKind().Kind == "ConfigMap" && accessor.GetName() == "ocm-tls-profile" {
						assert.Equal(t, "open-cluster-management-agent", accessor.GetNamespace(), "Object: %s/%s", obj.GetObjectKind().GroupVersionKind(), accessor.GetName())
					} else if obj.GetObjectKind().GroupVersionKind().Kind == "PrometheusRule" && accessor.GetName() == "uwl-rules-additional" {
						assert.Equal(t, "target-namespace", accessor.GetNamespace(), "Object: %s/%s", obj.GetObjectKind().GroupVersionKind(), accessor.GetName())
					} else {
						installNamespace := addonfactory.AddonDefaultInstallNamespace
						if tc.InstallNamespace != "" {
							installNamespace = tc.InstallNamespace
						}
						assert.Equal(t, installNamespace, accessor.GetNamespace(), "Object: %s/%s", obj.GetObjectKind().GroupVersionKind(), accessor.GetName())
					}
				}
			}
		})
	}
}

func TestHelmBuild_Metrics_HCP(t *testing.T) {
	t.Setenv("UNIT_TEST", "true")
	scheme := runtime.NewScheme()
	assert.NoError(t, kubescheme.AddToScheme(scheme))
	assert.NoError(t, batchv1.AddToScheme(scheme))
	assert.NoError(t, configv1.AddToScheme(scheme))
	assert.NoError(t, cooprometheusv1alpha1.AddToScheme(scheme))
	assert.NoError(t, monitoringv1alpha1.AddToScheme(scheme))
	assert.NoError(t, prometheusv1.AddToScheme(scheme))
	assert.NoError(t, cooprometheusv1.AddToScheme(scheme))
	assert.NoError(t, clusterv1.Install(scheme))
	assert.NoError(t, addonapiv1beta1.Install(scheme))
	assert.NoError(t, workv1.Install(scheme))

	hubNamespace := "open-cluster-management-observability"

	// add a cluster id
	clusterVersion := &configv1.ClusterVersion{
		Name: "version",
		Spec: configv1.ClusterVersionSpec{
			ClusterID: configv1.ClusterID(testClusterID),
		},
	}

	clientObjects := []client.Object{clusterVersion}
	configReferences := []addonapiv1beta1.ConfigReference{}

	// Add hcp scrape configs and rules
	etcdHcpScrapeConfig := &cooprometheusv1alpha1.ScrapeConfig{
		Kind:       cooprometheusv1alpha1.ScrapeConfigsKind,
		APIVersion: cooprometheusv1alpha1.SchemeGroupVersion.Identifier(),
		Name:       "etcd-base",
		Namespace:  hubNamespace,
		Labels:     config.EtcdHcpUserWorkloadPrometheusMatchLabels,
		Spec: cooprometheusv1alpha1.ScrapeConfigSpec{
			Params: map[string][]string{
				"match[]": {
					`{__name__="etcd_metric"}`,
				},
			},
		},
	}
	apiserverHcpScrapeConfig := &cooprometheusv1alpha1.ScrapeConfig{
		Kind:       cooprometheusv1alpha1.ScrapeConfigsKind,
		APIVersion: cooprometheusv1alpha1.SchemeGroupVersion.Identifier(),
		Name:       "apiserver-base",
		Namespace:  hubNamespace,
		Labels:     config.ApiserverHcpUserWorkloadPrometheusMatchLabels,
		Spec: cooprometheusv1alpha1.ScrapeConfigSpec{
			Params: map[string][]string{
				"match[]": {
					`{__name__="apiserver_metric"}`,
				},
			},
		},
	}
	etcdHcpRule := &prometheusv1.PrometheusRule{
		Kind:       prometheusv1.PrometheusRuleKind,
		APIVersion: prometheusv1.SchemeGroupVersion.Identifier(),
		Name:       "etcd-base",
		Namespace:  hubNamespace,
		Labels:     config.EtcdHcpUserWorkloadPrometheusMatchLabels,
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
	}
	apiserverHcpRule := &prometheusv1.PrometheusRule{
		Kind:       prometheusv1.PrometheusRuleKind,
		APIVersion: prometheusv1.SchemeGroupVersion.Identifier(),
		Name:       "apiserver-base",
		Namespace:  hubNamespace,
		Labels:     config.ApiserverHcpUserWorkloadPrometheusMatchLabels,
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
	}

	configReferences = append(configReferences, newConfigReference(etcdHcpScrapeConfig), newConfigReference(apiserverHcpScrapeConfig), newConfigReference(etcdHcpRule), newConfigReference(apiserverHcpRule))
	clientObjects = append(clientObjects, etcdHcpScrapeConfig, apiserverHcpScrapeConfig, etcdHcpRule, apiserverHcpRule)

	// Add secrets needed for the agent connection to the hub
	clientObjects = append(clientObjects, newSecret(config.HubCASecretName, hubNamespace))
	clientObjects = append(clientObjects, newSecret(config.ClientCertSecretName, hubNamespace))

	// Add alertmanager secrets
	clientObjects = append(clientObjects, newSecret(config.AlertmanagerAccessorSecretName, hubNamespace))

	// Setup a spoke OpenShift cluster (not local-cluster, no hub-side HostedCluster needed)
	managedCluster := addontesting.NewManagedCluster("spoke-1")
	managedCluster.Labels = map[string]string{
		addoncfg.ManagedClusterLabelClusterID: testClusterID,
		clusterinfov1beta1.LabelKubeVendor:    string(clusterinfov1beta1.KubeVendorOpenShift),
		clusterinfov1beta1.OCPVersionMajor:    "5",
	}
	clientObjects = append(clientObjects, managedCluster)

	// Images overrides configMap
	imagesCM := &corev1.ConfigMap{
		Name:      "images-list",
		Namespace: hubNamespace,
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
	clientObjects = append(clientObjects, imagesCM)

	cmao := newCMOA()
	clientObjects = append(clientObjects, cmao)

	// Setup the fake k8s client
	client := fakeclient.NewClientBuilder().
		WithInterceptorFuncs(ensureGVKIsSet(scheme)).
		WithScheme(scheme).
		WithObjects(clientObjects...).
		Build()

	// Setup the fake addon client
	getter := mockAODCGetter{newAddonDeploymentConfig()}
	addonConfigValuesFn := addonfactory.GetAddOnDeploymentConfigValues(
		getter,
		addonfactory.ToAddOnCustomizedVariableValues,
	)

	// generate default agent resources
	defaultStack := internalres.DefaultStackResources{
		Client:       client,
		CMAO:         cmao,
		AddonOptions: newAddonOptions(true, true),
		Logger:       klog.Background(),
	}
	dc, err := defaultStack.Reconcile(context.Background())
	require.NoError(t, err)
	err = common.EnsureAddonConfig(context.Background(), klog.Background(), client, dc)
	require.NoError(t, err)

	promAgents := cooprometheusv1alpha1.PrometheusAgentList{}
	err = client.List(context.Background(), &promAgents)
	require.NoError(t, err)
	require.Len(t, promAgents.Items, 2)
	configReferences = append(configReferences, newConfigReference(&promAgents.Items[0]), newConfigReference(&promAgents.Items[1]))

	// Register the addon for the managed cluster
	managedClusterAddOn := addontesting.NewAddon("test", "spoke-1")
	managedClusterAddOn.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{}
	managedClusterAddOn.Status.ConfigReferences = append(managedClusterAddOn.Status.ConfigReferences, configReferences...)

	// Wire everything together to a fake addon instance
	agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.MetricsChartDir).
		WithGetValuesFuncs(addonConfigValuesFn, fakeGetValues(client, false, true, "", nil, nil, addon.NodeExporterOptions{}, false, false, nil)).
		WithAgentRegistrationOption(&agent.RegistrationOption{}).
		WithScheme(scheme).
		BuildHelmAgentAddon()
	require.NoError(t, err)

	// Render manifests and return them as k8s runtime objects
	objects, err := agentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
	require.NoError(t, err)
	clientObjs := runtimeToClientObjects(t, objects)

	// HCP PrometheusRules are delivered with their original component labels preserved for spoke endpoint-operator discovery.
	etcdRules := common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](clientObjs, config.EtcdHcpUserWorkloadPrometheusMatchLabels)
	apiserverRules := common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](clientObjs, config.ApiserverHcpUserWorkloadPrometheusMatchLabels)
	assert.Len(t, etcdRules, 1)
	assert.Len(t, apiserverRules, 1)

	// HCP ScrapeConfigs are delivered with federation filter and original component labels preserved,
	// and must be selected by the UWL PrometheusAgent's ScrapeConfigSelector.
	etcdSCs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](clientObjs, config.EtcdHcpUserWorkloadPrometheusMatchLabels)
	apiserverSCs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](clientObjs, config.ApiserverHcpUserWorkloadPrometheusMatchLabels)
	require.Len(t, etcdSCs, 1)
	require.Len(t, apiserverSCs, 1)

	uwlAgents := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.PrometheusAgent](clientObjs, config.UserWorkloadPrometheusMatchLabels)
	require.Len(t, uwlAgents, 1)
	scSelector, err := metav1.LabelSelectorAsSelector(uwlAgents[0].Spec.ScrapeConfigSelector)
	require.NoError(t, err)
	assert.True(t, scSelector.Matches(labels.Set(etcdSCs[0].Labels)))
	assert.True(t, scSelector.Matches(labels.Set(apiserverSCs[0].Labels)))

	// MCOA no longer generates HCP ServiceMonitors on the hub; endpoint-monitoring-operator manages them on each cluster.
	serviceMonitors := common.FilterResourcesByLabelSelector[*prometheusv1.ServiceMonitor](clientObjs, nil)
	assert.Len(t, serviceMonitors, 3) // meta monitoring, obo-prometheus operator, endpoint-monitoring-operator

	// Verify endpoint-monitoring-operator ClusterRole grants what the HCP ServiceMonitor and PrometheusRule
	// reconciler needs, and no more.
	clusterRoles := common.FilterResourcesByLabelSelector[*rbacv1.ClusterRole](clientObjs, nil)
	findClusterRole := func(name string) *rbacv1.ClusterRole {
		idx := slices.IndexFunc(clusterRoles, func(cr *rbacv1.ClusterRole) bool { return cr.Name == name })
		require.NotEqual(t, -1, idx, "ClusterRole %s must exist", name)
		return clusterRoles[idx]
	}

	emoRole := findClusterRole("acm-endpoint-monitoring-operator")
	assert.True(t, rulesAllow(emoRole.Rules, "hypershift.openshift.io", "hostedclusters", "get", "list"))
	assert.False(t, rulesAllow(emoRole.Rules, "hypershift.openshift.io", "hostedclusters", "watch"), "hostedclusters are listed, not watched")
	for _, resource := range []string{"servicemonitors", "prometheusrules"} {
		assert.True(t, rulesAllow(emoRole.Rules, "monitoring.coreos.com", resource, "get", "list", "watch", "create", "update", "patch", "delete"), resource)
	}

	// The pre-delete cleanup job removes the HCP ServiceMonitors and PrometheusRules managed by endpoint-monitoring-operator.
	cleanupRole := findClusterRole("acm-observability-addon-cleanup")
	for _, resource := range []string{"servicemonitors", "prometheusrules"} {
		assert.True(t, rulesAllow(cleanupRole.Rules, "monitoring.coreos.com", resource, "list", "delete"), resource)
		assert.False(t, rulesAllow(cleanupRole.Rules, "monitoring.coreos.com", resource, "create"), resource)
	}
}

// rulesAllow returns true when a single rule grants all the verbs on the resource of the API group.
func rulesAllow(rules []rbacv1.PolicyRule, apiGroup, resource string, verbs ...string) bool {
	return slices.ContainsFunc(rules, func(rule rbacv1.PolicyRule) bool {
		if !slices.Contains(rule.APIGroups, apiGroup) || !slices.Contains(rule.Resources, resource) {
			return false
		}
		for _, verb := range verbs {
			if !slices.Contains(rule.Verbs, verb) {
				return false
			}
		}
		return true
	})
}

func newAddonDeploymentConfig() *addonapiv1beta1.AddOnDeploymentConfig {
	return &addonapiv1beta1.AddOnDeploymentConfig{
		Kind:       "AddOnDeploymentConfig",
		APIVersion: addonapiv1beta1.GroupVersion.String(),
		Name:       "multicluster-observability-addon",
		Namespace:  "open-cluster-management-observability",
		Spec: addonapiv1beta1.AddOnDeploymentConfigSpec{
			CustomizedVariables: []addonapiv1beta1.CustomizedVariable{
				{
					Name:  "loggingSubscriptionChannel",
					Value: "stable-5.9",
				},
			},
		},
	}
}

func newSecret(name, ns string) *corev1.Secret {
	return &corev1.Secret{
		Name:      name,
		Namespace: ns,
		Data: map[string][]byte{
			"key":  []byte("data"),
			"pass": []byte("data"),
		},
	}
}

func fakeGetValues(k8s client.Client, platformMetrics, userWorkloadMetrics bool, installNs string, resReqs []addonapiv1beta1.ContainerResourceRequirements, registries []addonapiv1beta1.ImageMirror, nodeExporterOpts addon.NodeExporterOptions, alertsEnabled, thanosOperatorEnabled bool, proxyConfig *addon.ProxyConfig, networkPoliciesEnabled ...bool) addonfactory.GetValuesFunc {
	return func(
		cluster *clusterv1.ManagedCluster,
		mcAddon *addonapiv1beta1.ManagedClusterAddOn,
	) (addonfactory.Values, error) {
		optionsBuilder := handlers.OptionsBuilder{
			Client: k8s,
		}

		hubEp, _ := url.Parse("http://remote-write.example.com")

		addonOpts := addon.Options{
			Platform: addon.PlatformOptions{
				Metrics: addon.MetricsOptions{
					CollectionEnabled: platformMetrics,
					HubEndpoint:       *hubEp,
					NodeExporter:      nodeExporterOpts,
					AlertsEnabled:     alertsEnabled,
				},
			},
			UserWorkloads: addon.UserWorkloadOptions{
				Metrics: addon.MetricsOptions{
					CollectionEnabled: userWorkloadMetrics,
					AlertsEnabled:     alertsEnabled,
				},
			},
			Registries:            registries,
			ThanosOperatorEnabled: thanosOperatorEnabled,
		}

		if proxyConfig != nil {
			addonOpts.ProxyConfig = *proxyConfig
		}

		if installNs != "" {
			addonOpts.InstallNamespace = installNs
		}

		if resReqs != nil {
			addonOpts.ResourceReqs = resReqs
		}

		// opts, err := optionsBuilder.Build(context.Background(), mcAddon, cluster, addon.MetricsOptions{CollectionEnabled: platformMetrics, HubEndpoint: hubEp}, addon.MetricsOptions{CollectionEnabled: userWorkloadMetrics})
		opts, err := optionsBuilder.Build(context.Background(), mcAddon, cluster, addonOpts)
		if err != nil {
			return nil, err
		}

		helmValues, err := manifests.BuildValues(opts)
		if err != nil {
			return nil, err
		}

		// Mirrors the hub-only gating applied in internal/addon/helm/values.go: the
		// thanos-operator controller/CRDs are only ever deployed to the hub cluster, even
		// when thanos-operator mode (and therefore MCOA gateway alert/metrics forwarding) is
		// enabled for every cluster.
		helmValues.ThanosOperator.Enabled = thanosOperatorEnabled && common.IsHubCluster(cluster)

		vals, err := addonfactory.JsonStructToValues(helmValues)
		if err != nil {
			return nil, err
		}
		if len(networkPoliciesEnabled) > 0 && networkPoliciesEnabled[0] {
			vals["global"] = map[string]any{"networkPoliciesEnabled": true}
		}

		return vals, nil
	}
}

// assertKubeRBACProxyTLSArgs verifies that the kube-rbac-proxy container
// carries the TLS profile flags derived from the ocm-tls-profile feedback.
func assertKubeRBACProxyTLSArgs(t *testing.T, owner string, containers []corev1.Container) {
	t.Helper()

	var rbacProxy *corev1.Container
	for i, c := range containers {
		if c.Name == "kube-rbac-proxy" {
			rbacProxy = &containers[i]
			break
		}
	}
	require.NotNil(t, rbacProxy, "kube-rbac-proxy sidecar missing on %s", owner)
	assert.Contains(t, rbacProxy.Args, "--tls-min-version=VersionTLS13")
	assert.Contains(t, rbacProxy.Args, "--tls-cipher-suites=TLS_AES_128_GCM_SHA256,TLS_AES_256_GCM_SHA384")
	assert.Contains(t, rbacProxy.Args, "--tls-curve-preferences=29,23")
}

func newConfigReference(obj client.Object) addonapiv1beta1.ConfigReference {
	resource := strings.ToLower(obj.GetObjectKind().GroupVersionKind().Kind) + "s"

	return addonapiv1beta1.ConfigReference{
		Group:    obj.GetObjectKind().GroupVersionKind().Group,
		Resource: resource,
		DesiredConfig: &addonapiv1beta1.ConfigSpecHash{
			Namespace: obj.GetNamespace(),
			Name:      obj.GetName(),
			SpecHash:  "dummy",
		},
	}
}

func runtimeToClientObjects(t *testing.T, objs []runtime.Object) []client.Object {
	clientObjs := make([]client.Object, 0, len(objs))
	for _, obj := range objs {
		co, ok := obj.(client.Object)
		if !ok {
			t.Fatalf("failed to convert %q to client.Object", obj.GetObjectKind().GroupVersionKind())
		}
		clientObjs = append(clientObjs, co)

	}
	return clientObjs
}

func formatObjects(objects []client.Object) string {
	s := []string{}
	for _, o := range objects {
		s = append(s, fmt.Sprintf("%s/%s/%s", o.GetObjectKind().GroupVersionKind().Kind, o.GetNamespace(), o.GetName()))
	}
	return strings.Join(s, "\n")
}

func newAddonOptions(platformEnabled, uwlEnabled bool) addon.Options {
	hubEp, _ := url.Parse("http://remote-write.example.com")
	return addon.Options{
		Platform: addon.PlatformOptions{
			Metrics: addon.MetricsOptions{
				CollectionEnabled: platformEnabled,
				HubEndpoint:       *hubEp,
			},
		},
		UserWorkloads: addon.UserWorkloadOptions{
			Metrics: addon.MetricsOptions{
				CollectionEnabled: uwlEnabled,
			},
		},
	}
}

func newCMOA() *addonapiv1beta1.ClusterManagementAddOn {
	return &addonapiv1beta1.ClusterManagementAddOn{
		Name: addoncfg.Name,
		UID:  types.UID("test-cmao-uid"),
		Spec: addonapiv1beta1.ClusterManagementAddOnSpec{
			InstallStrategy: addonapiv1beta1.InstallStrategy{
				Placements: []addonapiv1beta1.PlacementStrategy{
					{
						Namespace: "placement-ns",
						Name:      "placement-name",
					},
				},
			},
		},
	}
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

func ensureGVKIsSet(scheme *runtime.Scheme) interceptor.Funcs {
	return interceptor.Funcs{
		Get: func(ctx context.Context, clientww client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			err := clientww.Get(ctx, key, obj, opts...)
			if err != nil {
				return err
			}
			gvk, err := apiutil.GVKForObject(obj, scheme)
			if err == nil {
				obj.GetObjectKind().SetGroupVersionKind(gvk)
			}
			return nil
		},
		List: func(ctx context.Context, clientww client.WithWatch, obj client.ObjectList, opts ...client.ListOption) error {
			err := clientww.List(ctx, obj, opts...)
			if err != nil {
				return err
			}
			return meta.EachListItem(obj, func(object runtime.Object) error {
				gvk, err := apiutil.GVKForObject(object, scheme)
				if err != nil {
					return nil
				}
				object.GetObjectKind().SetGroupVersionKind(gvk)
				return nil
			})
		},
	}
}

func findServicePortByName(ports []corev1.ServicePort, name string) *corev1.ServicePort {
	for i := range ports {
		if ports[i].Name == name {
			return &ports[i]
		}
	}
	return nil
}

func findContainerPortByName(ports []corev1.ContainerPort, name string) *corev1.ContainerPort {
	for i := range ports {
		if ports[i].Name == name {
			return &ports[i]
		}
	}
	return nil
}

func renderMetricsAddon(t *testing.T, isOCP, platformMetrics, userMetrics, npEnabled bool, proxyConfig *addon.ProxyConfig) []client.Object {
	t.Helper()
	t.Setenv("UNIT_TEST", "true")
	hubNamespace := "open-cluster-management-observability"

	scheme := runtime.NewScheme()
	require.NoError(t, kubescheme.AddToScheme(scheme))
	require.NoError(t, monitoringv1alpha1.AddToScheme(scheme))
	require.NoError(t, cooprometheusv1.AddToScheme(scheme))
	require.NoError(t, cooprometheusv1alpha1.AddToScheme(scheme))
	require.NoError(t, clusterv1.Install(scheme))
	require.NoError(t, addonapiv1beta1.Install(scheme))
	require.NoError(t, workv1.Install(scheme))
	require.NoError(t, apiextensionsv1.AddToScheme(scheme))
	require.NoError(t, configv1.Install(scheme))
	require.NoError(t, prometheusv1.AddToScheme(scheme))
	require.NoError(t, clusterinfov1beta1.AddToScheme(scheme))

	clientObjects := []client.Object{
		&corev1.Namespace{Name: hubNamespace},
		&configv1.ClusterVersion{
			Name: "version",
			Spec: configv1.ClusterVersionSpec{
				ClusterID: configv1.ClusterID(testClusterID),
			},
		},
		newSecret(config.HubCASecretName, hubNamespace),
		newSecret(config.ClientCertSecretName, hubNamespace),
		newSecret(config.AlertmanagerAccessorSecretName, hubNamespace),
		newCMOA(),
		newManifestWork("cluster-1"),
		&corev1.ConfigMap{
			Name:      config.ImagesConfigMapObjKey.Name,
			Namespace: config.ImagesConfigMapObjKey.Namespace,
			Data: map[string]string{
				"obo_prometheus_rhel9_operator": "quay.io/prometheus/obo-operator",
				"prometheus_config_reloader":    "quay.io/prometheus/config-reloader",
				"kube_rbac_proxy":               "quay.io/kube/rbac-proxy",
				"kube_state_metrics":            "quay.io/kube/kube-state-metrics",
				"node_exporter":                 "quay.io/kube/node-exporter",
				"prometheus":                    "quay.io/prometheus/prometheus",
				"endpoint_monitoring_operator":  "quay.io/stolostron/endpoint-monitoring-operator",
			},
		},
	}

	managedCluster := addontesting.NewManagedCluster("cluster-1")
	managedCluster.Labels = map[string]string{
		addoncfg.ManagedClusterLabelClusterID: testClusterID,
	}
	if isOCP {
		managedCluster.Labels[clusterinfov1beta1.LabelKubeVendor] = string(clusterinfov1beta1.KubeVendorOpenShift)
		managedCluster.Labels[clusterinfov1beta1.OCPVersionMajor] = "5"
	}
	clientObjects = append(clientObjects, managedCluster)

	aodc := newAddonDeploymentConfig()
	clientObjects = append(clientObjects, aodc)

	client := fakeclient.NewClientBuilder().
		WithInterceptorFuncs(ensureGVKIsSet(scheme)).
		WithScheme(scheme).
		WithObjects(clientObjects...).
		Build()

	getter := mockAODCGetter{aodc}
	addonConfigValuesFn := addonfactory.GetAddOnDeploymentConfigValues(
		getter,
		addonfactory.ToAddOnCustomizedVariableValues,
		addonfactory.ToAddOnResourceRequirementsValues,
	)

	addonOpts := newAddonOptions(true, true)
	defaultStack := internalres.DefaultStackResources{
		Client:             client,
		CMAO:               newCMOA(),
		AddonOptions:       addonOpts,
		Logger:             klog.Background(),
		KubeRBACProxyImage: "quay.io/kube/rbac-proxy",
		PrometheusImage:    "quay.io/prometheus/prometheus",
	}
	dc, err := defaultStack.Reconcile(t.Context())
	require.NoError(t, err)
	require.NoError(t, common.EnsureAddonConfig(t.Context(), klog.Background(), client, dc))

	promAgents := cooprometheusv1alpha1.PrometheusAgentList{}
	require.NoError(t, client.List(t.Context(), &promAgents))

	var configReferences []addonapiv1beta1.ConfigReference
	configReferences = append(configReferences, newConfigReference(aodc))
	for i := range promAgents.Items {
		configReferences = append(configReferences, newConfigReference(&promAgents.Items[i]))
	}

	managedClusterAddOn := addontesting.NewAddon("test", "cluster-1")
	managedClusterAddOn.Status.ConfigReferences = configReferences

	agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.MetricsChartDir).
		WithGetValuesFuncs(addonConfigValuesFn, fakeGetValues(client, platformMetrics, userMetrics, "", nil, nil, addon.NodeExporterOptions{}, false, false, proxyConfig, npEnabled)).
		WithAgentRegistrationOption(&agent.RegistrationOption{}).
		WithScheme(scheme).
		BuildHelmAgentAddon()
	require.NoError(t, err)

	objects, err := agentAddon.Manifests(t.Context(), managedCluster, managedClusterAddOn)
	require.NoError(t, err)

	return runtimeToClientObjects(t, objects)
}

func TestHelmBuild_Metrics_NetworkPolicies(t *testing.T) {
	t.Run("NetworkPolicies disabled", func(t *testing.T) {
		objects := renderMetricsAddon(t, true, true, false, false, nil)
		netPols := common.FilterResourcesByLabelSelector[*networkingv1.NetworkPolicy](objects, nil)
		assert.Empty(t, netPols, "0 NetworkPolicy resources rendered when disabled")
	})

	t.Run("OCP with platform metrics", func(t *testing.T) {
		objects := renderMetricsAddon(t, true, true, false, true, nil)
		netPols := common.FilterResourcesByLabelSelector[*networkingv1.NetworkPolicy](objects, nil)
		require.Len(t, netPols, 3, "Exactly 3 NetworkPolicy objects rendered on OCP")

		netPolMap := make(map[string]*networkingv1.NetworkPolicy)
		for _, np := range netPols {
			netPolMap[np.GetName()] = np
		}

		emoNP, ok := netPolMap["endpoint-monitoring-operator"]
		require.True(t, ok, "endpoint-monitoring-operator NetworkPolicy rendered")
		poNP, ok := netPolMap["prometheus-operator"]
		require.True(t, ok, "prometheus-operator NetworkPolicy rendered")
		agentNP, ok := netPolMap["platform-metrics-collector"]
		require.True(t, ok, "platform-metrics-collector NetworkPolicy rendered")

		// PodSelector verification against actual rendered Deployments
		deployments := common.FilterResourcesByLabelSelector[*appsv1.Deployment](objects, nil)
		depMap := make(map[string]*appsv1.Deployment)
		for _, dep := range deployments {
			depMap[dep.GetName()] = dep
		}

		emoDep, ok := depMap["endpoint-monitoring-operator"]
		require.True(t, ok)
		for k, v := range emoNP.Spec.PodSelector.MatchLabels {
			assert.Equal(t, emoDep.Spec.Template.Labels[k], v, "EMO pod selector %s must match deployment", k)
		}

		poDep, ok := depMap["prometheus-operator"]
		require.True(t, ok)
		for k, v := range poNP.Spec.PodSelector.MatchLabels {
			assert.Equal(t, poDep.Spec.Template.Labels[k], v, "PO pod selector %s must match deployment", k)
		}

		assert.Equal(t, "platform-metrics-collector", agentNP.Spec.PodSelector.MatchLabels["app.kubernetes.io/instance"])
		assert.Equal(t, "prometheus-agent", agentNP.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"])
		assert.Equal(t, "multicluster-observability-addon", agentNP.Spec.PodSelector.MatchLabels["app.kubernetes.io/part-of"])

		// Ingress assertions: All 3 have explicit non-empty From peers with namespaceSelector {openshift.io/cluster-monitoring: "true"} + podSelector {app.kubernetes.io/name: prometheus}
		for _, np := range []*networkingv1.NetworkPolicy{emoNP, poNP, agentNP} {
			require.NotEmpty(t, np.Spec.Ingress, "Ingress must not be empty for %s", np.GetName())
			require.NotEmpty(t, np.Spec.Ingress[0].From, "Ingress From must not be empty for %s", np.GetName())
			peer := np.Spec.Ingress[0].From[0]
			require.NotNil(t, peer.NamespaceSelector)
			assert.Equal(t, "true", peer.NamespaceSelector.MatchLabels["openshift.io/cluster-monitoring"])
			require.NotNil(t, peer.PodSelector)
			assert.Equal(t, "prometheus", peer.PodSelector.MatchLabels["app.kubernetes.io/name"])
		}

		// Exact integer ports
		require.Len(t, emoNP.Spec.Ingress[0].Ports, 1)
		assert.Equal(t, int32(8443), emoNP.Spec.Ingress[0].Ports[0].Port.IntVal)

		require.Len(t, poNP.Spec.Ingress[0].Ports, 1)
		assert.Equal(t, int32(9092), poNP.Spec.Ingress[0].Ports[0].Port.IntVal)

		require.Len(t, agentNP.Spec.Ingress[0].Ports, 1)
		assert.Equal(t, int32(9092), agentNP.Spec.Ingress[0].Ports[0].Port.IntVal)
		for _, p := range agentNP.Spec.Ingress[0].Ports {
			assert.NotEqual(t, int32(9091), p.Port.IntVal, "9091 must be absent from agent ingress")
		}

		// Egress assertions: No empty catch-all, DNS (53, 5353 UDP+TCP), API server (443, 6443), agent federation (9091)
		for _, np := range []*networkingv1.NetworkPolicy{emoNP, poNP, agentNP} {
			for _, eg := range np.Spec.Egress {
				assert.False(t, len(eg.Ports) == 0 && len(eg.To) == 0, "No policy contains an empty catch-all egress rule: %s", np.GetName())
			}
		}

		// Agent federation egress check
		foundFederation := false
		for _, eg := range agentNP.Spec.Egress {
			for _, p := range eg.Ports {
				if p.Port != nil && p.Port.IntVal == 9091 {
					foundFederation = true
					require.NotEmpty(t, eg.To)
					require.NotNil(t, eg.To[0].NamespaceSelector)
					assert.Equal(t, "true", eg.To[0].NamespaceSelector.MatchLabels["openshift.io/cluster-monitoring"])
				}
			}
		}
		assert.True(t, foundFederation, "Agent egress must allow port 9091 federation")
	})

	t.Run("Non-OCP with platform metrics", func(t *testing.T) {
		objects := renderMetricsAddon(t, false, true, false, true, nil)
		netPols := common.FilterResourcesByLabelSelector[*networkingv1.NetworkPolicy](objects, nil)
		require.Len(t, netPols, 3, "Exactly 3 NetworkPolicy objects rendered on non-OCP")

		netPolMap := make(map[string]*networkingv1.NetworkPolicy)
		for _, np := range netPols {
			netPolMap[np.GetName()] = np
		}
		emoNP := netPolMap["endpoint-monitoring-operator"]
		poNP := netPolMap["prometheus-operator"]
		agentNP := netPolMap["platform-metrics-collector"]
		require.NotNil(t, emoNP)
		require.NotNil(t, poNP)
		require.NotNil(t, agentNP)

		for _, np := range []*networkingv1.NetworkPolicy{emoNP, poNP, agentNP} {
			require.NotEmpty(t, np.Spec.Ingress)
			require.NotEmpty(t, np.Spec.Ingress[0].From)
			peer := np.Spec.Ingress[0].From[0]
			assert.Nil(t, peer.NamespaceSelector, "NamespaceSelector must be nil for same-namespace restriction: %s", np.GetName())
			require.NotNil(t, peer.PodSelector)
			assert.Equal(t, "prometheus", peer.PodSelector.MatchLabels["app.kubernetes.io/name"])
			assert.Equal(t, "multicluster-observability-addon", peer.PodSelector.MatchLabels["app.kubernetes.io/part-of"])
		}

		// Ports: 8080 (EMO), 8080 (prometheus-operator), 9090 (platform-agent)
		assert.Equal(t, int32(8080), emoNP.Spec.Ingress[0].Ports[0].Port.IntVal)
		assert.Equal(t, int32(8080), poNP.Spec.Ingress[0].Ports[0].Port.IntVal)
		assert.Equal(t, int32(9090), agentNP.Spec.Ingress[0].Ports[0].Port.IntVal)

		// Verify Services and ServiceMonitors
		services := common.FilterResourcesByLabelSelector[*corev1.Service](objects, nil)
		svcMap := make(map[string]*corev1.Service)
		for _, s := range services {
			svcMap[s.GetName()] = s
		}
		emoSvc := svcMap["endpoint-monitoring-operator-metrics"]
		require.NotNil(t, emoSvc)
		assert.Equal(t, int32(8080), emoSvc.Spec.Ports[0].Port)

		agentSvc := svcMap["platform-metrics-collector"]
		require.NotNil(t, agentSvc)
		assert.Equal(t, int32(9090), agentSvc.Spec.Ports[0].Port)
		assert.Equal(t, "web", agentSvc.Spec.Ports[0].TargetPort.StrVal)

		smList := common.FilterResourcesByLabelSelector[*cooprometheusv1.ServiceMonitor](objects, nil)
		smMap := make(map[string]*cooprometheusv1.ServiceMonitor)
		for _, sm := range smList {
			smMap[sm.GetName()] = sm
		}
		emoSM := smMap["endpoint-monitoring-operator-metrics"]
		require.NotNil(t, emoSM)
		require.NotEmpty(t, emoSM.Spec.Endpoints)
		assert.Equal(t, cooprometheusv1.Scheme("http"), *emoSM.Spec.Endpoints[0].Scheme)
	})

	t.Run("Non-OCP without metrics (RS-only)", func(t *testing.T) {
		objects := renderMetricsAddon(t, false, false, false, true, nil)
		netPols := common.FilterResourcesByLabelSelector[*networkingv1.NetworkPolicy](objects, nil)
		require.Len(t, netPols, 1, "Only endpoint-monitoring-operator NetworkPolicy is rendered")
		assert.Equal(t, "endpoint-monitoring-operator", netPols[0].GetName())
		assert.Empty(t, netPols[0].Spec.Ingress, "Spec.Ingress is empty ([]), denying all inbound traffic on port 8080")
	})

	t.Run("Proxy / Custom Hub Port", func(t *testing.T) {
		proxyU, err := url.Parse("https://proxy.example.com:8443")
		require.NoError(t, err)
		objects := renderMetricsAddon(t, true, true, false, true, &addon.ProxyConfig{
			HTTPSProxy: proxyU,
		})
		netPols := common.FilterResourcesByLabelSelector[*networkingv1.NetworkPolicy](objects, nil)
		netPolMap := make(map[string]*networkingv1.NetworkPolicy)
		for _, np := range netPols {
			netPolMap[np.GetName()] = np
		}

		assertHasPort := func(np *networkingv1.NetworkPolicy, port int32) bool {
			for _, eg := range np.Spec.Egress {
				for _, p := range eg.Ports {
					if p.Port != nil && p.Port.IntVal == port {
						return true
					}
				}
			}
			return false
		}

		agentNP := netPolMap["platform-metrics-collector"]
		require.NotNil(t, agentNP)
		assert.True(t, assertHasPort(agentNP, 8443), "agent egress must include port 8443")
		assert.True(t, assertHasPort(agentNP, 443), "agent egress must include port 443")

		emoNP := netPolMap["endpoint-monitoring-operator"]
		require.NotNil(t, emoNP)
		assert.True(t, assertHasPort(emoNP, 8443), "EMO egress must include port 8443")
		assert.True(t, assertHasPort(emoNP, 443), "EMO egress must include port 443")
	})
}
