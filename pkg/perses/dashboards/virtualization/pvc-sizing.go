package virtualization

import (
	"github.com/perses/community-mixins/pkg/dashboards"
	"github.com/perses/perses/go-sdk/dashboard"
	listVar "github.com/perses/perses/go-sdk/variable/list-variable"
	labelValuesVar "github.com/perses/plugins/prometheus/sdk/go/variable/label-values"
	panels "github.com/stolostron/multicluster-observability-addon/pkg/perses/panels/virtualization"
)

func BuildPVCSizing(project, datasource string) (dashboard.Builder, error) {
	filter := func(name, title, matchers string) dashboard.Option {
		return dashboard.AddVariable(name, listVar.List(
			labelValuesVar.PrometheusLabelValues(name, dashboards.AddVariableDatasource(datasource),
				labelValuesVar.Matchers(panels.PVCOriginalMetric+matchers)),
			listVar.DisplayName(title), listVar.AllowMultiple(true), listVar.AllowAllValue(true),
			listVar.CustomAllValue(".*"), listVar.DefaultValues("$__all"),
		))
	}
	return dashboard.New("acm-virtualization-pvc-sizing", dashboard.ProjectName(project),
		dashboard.Name("Virtualization / PVC Allocation Breakdown"),
		dashboard.Description("Requires CDI PVC sizing annotations and numeric sizing gauges collected at the hub. PVCs with only the older sizing labels are excluded from totals and tables. Missing data does not mean zero inflation."),
		filter("cluster", "Cluster", ""), filter("namespace", "Namespace", `{cluster=~"$cluster"}`),
		filter("storageclass", "Storage Class", `{cluster=~"$cluster",namespace=~"$namespace"}`),
		filter("persistentvolumeclaim", "PVC", `{cluster=~"$cluster",namespace=~"$namespace",storageclass=~"$storageclass"}`),
		AddCustomPanelGroup("PVC Capacity", []GridItem{
			{X: 0, Y: 0, W: 6, H: 3},
			{X: 6, Y: 0, W: 6, H: 3},
			{X: 12, Y: 0, W: 6, H: 3},
			{X: 18, Y: 0, W: 6, H: 3},
			{X: 0, Y: 3, W: 24, H: 14},
			{X: 0, Y: 17, W: 12, H: 8},
			{X: 12, Y: 17, W: 12, H: 8},
		}, panels.PVCSizingPanels(datasource)...))
}
