package helm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	addonmetrics "github.com/stolostron/multicluster-observability-addon/internal/addon/metrics"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	"open-cluster-management.io/addon-framework/pkg/addonfactory"
	"open-cluster-management.io/addon-framework/pkg/addonmanager/addontesting"
	"open-cluster-management.io/addon-framework/pkg/agent"
	addonapiv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// TestRightSizingClustersCollector_RealChart renders the real chart with every right-sizing kind on, stores
// the objects in an addon ManifestWork as JSON, the way the API server stores them, and counts them with the
// real collector. It ties the collector's filters (API group, kind, namespace and rule names) to the chart:
// an OpenShift cluster gets every kind's rule, and a GKE cluster gets none.
func TestRightSizingClustersCollector_RealChart(t *testing.T) {
	aodc := &addonapiv1beta1.AddOnDeploymentConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "multicluster-observability-addon", Namespace: "open-cluster-management-observability"},
		Spec: addonapiv1beta1.AddOnDeploymentConfigSpec{CustomizedVariables: []addonapiv1beta1.CustomizedVariable{
			{Name: addon.KeyRightSizingDelegated, Value: "true"},
			{Name: addon.KeyPlatformNamespaceRightSizing, Value: "enabled"},
			{Name: addon.KeyPlatformVirtualizationRightSizing, Value: "enabled"},
			{Name: addon.KeyPlatformWorkloadRightSizing, Value: "enabled"},
			{Name: addon.KeyPlatformPodRightSizing, Value: "enabled"},
		}},
	}
	fakeKubeClient := fake.NewClientBuilder().WithScheme(scheme.Scheme).
		WithObjects(aodc, newImagesConfigMap(), newClusterVersion()).Build()
	agentAddon, err := addonfactory.NewAgentAddonFactory(addoncfg.Name, addon.FS, addoncfg.McoaChartDir).
		WithGetValuesFuncs(GetValuesFunc(t.Context(), fakeKubeClient, newTestGetter(aodc), logr.Discard())).
		WithAgentRegistrationOption(&agent.RegistrationOption{}).
		WithScheme(scheme.Scheme).
		BuildHelmAgentAddon()
	require.NoError(t, err)

	for _, tc := range []struct {
		cluster, vendor string
		count           int
	}{
		{cluster: "cluster-ocp", vendor: "OpenShift", count: 1},
		{cluster: "cluster-gke", vendor: "GKE", count: 0},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			mc := addontesting.NewManagedCluster(tc.cluster)
			mc.Labels = map[string]string{"vendor": tc.vendor}
			mca := addontesting.NewAddon("test", tc.cluster)
			mca.Status.ConfigReferences = []addonapiv1beta1.ConfigReference{{
				ConfigGroupResource: addonapiv1beta1.ConfigGroupResource{Group: "addon.open-cluster-management.io", Resource: "addondeploymentconfigs"},
				DesiredConfig: &addonapiv1beta1.ConfigSpecHash{ConfigReferent: addonapiv1beta1.ConfigReferent{
					Name: "multicluster-observability-addon", Namespace: "open-cluster-management-observability",
				}},
			}}
			objects, err := agentAddon.Manifests(t.Context(), mc, mca)
			require.NoError(t, err)

			mw := &workv1.ManifestWork{ObjectMeta: metav1.ObjectMeta{
				Name:      "addon-multicluster-observability-addon-deploy-0",
				Namespace: tc.cluster,
				Labels:    map[string]string{addoncfg.LabelOCMAddonName: addoncfg.Name},
			}}
			for _, o := range objects {
				raw, err := json.Marshal(o)
				require.NoError(t, err)
				mw.Spec.Workload.Manifests = append(mw.Spec.Workload.Manifests, workv1.Manifest{RawExtension: runtime.RawExtension{Raw: raw}})
			}

			workScheme := runtime.NewScheme()
			require.NoError(t, workv1.Install(workScheme))
			reader := fake.NewClientBuilder().WithScheme(workScheme).WithObjects(mw).Build()
			collector := addonmetrics.NewRightSizingClustersCollector(reader, logr.Discard())

			var expected strings.Builder
			expected.WriteString("# HELP acm_rightsizing_recommendation_managed_clusters Number of managed clusters whose addon ManifestWork holds the right-sizing recommendation rule of a kind.\n")
			expected.WriteString("# TYPE acm_rightsizing_recommendation_managed_clusters gauge\n")
			for _, kind := range []string{"namespace", "pod", "virtualization", "workload"} {
				fmt.Fprintf(&expected, "acm_rightsizing_recommendation_managed_clusters{kind=%q} %d\n", kind, tc.count)
			}
			require.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(expected.String()),
				"acm_rightsizing_recommendation_managed_clusters"))
		})
	}
}
