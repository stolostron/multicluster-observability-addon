package helm

import (
	"bytes"
	"maps"
	"os"
	"slices"
	"testing"
	"text/template"

	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func cooGrants(t *testing.T, role *rbacv1.ClusterRole) map[string][]string {
	t.Helper()
	grants := map[string][]string{}
	for _, rule := range role.Rules {
		if slices.Contains(rule.APIGroups, "authorization.observability.openshift.io") {
			require.Empty(t, rule.ResourceNames)
			for _, resource := range rule.Resources {
				grants[resource] = append(grants[resource], rule.Verbs...)
			}
		}
	}
	return grants
}

func TestManagerCOOAuthorization(t *testing.T) {
	data, err := os.ReadFile("../../../deploy/resources/cluster_role.yaml")
	require.NoError(t, err)
	var role rbacv1.ClusterRole
	require.NoError(t, yaml.Unmarshal(data, &role))
	require.Equal(t, "multicluster-observability-addon-manager", role.Name)
	require.Equal(t, map[string][]string{
		"prometheusagents": {"create", "update", "delete"},
	}, cooGrants(t, &role))
}

func TestWorkAgentCOOAuthorization(t *testing.T) {
	// Render just the RBAC template so the tests do not need unrelated metrics images or CRDs.
	data, err := addon.FS.ReadFile(addoncfg.McoaChartDir + "/templates/cluster-role.yaml")
	require.NoError(t, err)
	const labels = `{{define "mcoahelm.name"}}mcoa{{end}}{{define "mcoahelm.chart"}}mcoa{{end}}`
	tmpl, err := template.New("role").Parse(labels + string(data))
	require.NoError(t, err)

	for _, tc := range []struct {
		name    string
		metrics map[string]any
		extra   map[string][]string
	}{
		{name: "platform"},
		{
			name:    "non-OpenShift",
			metrics: map[string]any{"deployNonOCPStack": true},
			extra: map[string][]string{
				"prometheuses":    {"create", "update", "delete"},
				"servicemonitors": {"create", "update", "delete"},
			},
		},
		{
			name:    "existing monitoring stack",
			metrics: map[string]any{"monitoringStackPatches": []any{map[string]any{"name": "existing", "namespace": "test", "data": "[]"}}},
			extra: map[string][]string{
				"monitoringstacks": {"update"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rendered bytes.Buffer
			err := tmpl.Execute(&rendered, map[string]any{
				"Values":  map[string]any{"enabled": true, "metrics": tc.metrics},
				"Release": map[string]string{"Name": "test"},
			})
			require.NoError(t, err)
			var role rbacv1.ClusterRole
			require.NoError(t, yaml.Unmarshal(rendered.Bytes(), &role))
			require.Equal(t, "open-cluster-management:multicluster-observability-addon:klusterlet-work:agent", role.Name)
			require.Equal(t, "true", role.Labels["open-cluster-management.io/aggregate-to-work"])
			want := map[string][]string{
				"prometheusagents":  {"create", "update", "delete"},
				"persesdashboards":  {"create", "update", "delete"},
				"persesdatasources": {"create", "update", "delete"},
			}
			maps.Copy(want, tc.extra)
			require.Equal(t, want, cooGrants(t, &role))
		})
	}
}
