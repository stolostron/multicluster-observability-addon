package acm

import (
	"github.com/perses/perses/go-sdk/dashboard"
	panelgroup "github.com/perses/perses/go-sdk/panel-group"
	panels "github.com/stolostron/multicluster-observability-addon/pkg/perses/panels/acm"
)

func BuildACMMetricsCardinalityName(project string, datasource string, _ string) (dashboard.Builder, error) {
	return dashboard.New("acm-metrics-cardinality-name",
		dashboard.ProjectName(project),
		dashboard.Name("Metric Name Cardinality / Cluster / Namespace / Pod"),

		// Variables: metric_name → cluster → namespace → pod
		GetCardinalityMetricNameVariable(datasource),
		GetCardinalityClusterForMetricVariable(datasource),
		GetCardinalityNamespaceForNameVariable(datasource),
		GetCardinalityPodForNameVariable(datasource),

		AddCustomPanelGroupCollapsed("Dashboard Guide (Click to Expand)",
			[]GridItem{
				{X: 0, Y: 0, W: 24, H: 10},
			},
			panels.CardinalityNameGuide(),
		),

		// 15m estimates from the metrics inspector
		AddCustomPanelGroup("Cluster Cardinality & Churn for $metric_name (15m Estimate)",
			[]GridItem{
				{X: 0, Y: 0, W: 24, H: 8},
				{X: 0, Y: 8, W: 12, H: 10},
				{X: 12, Y: 8, W: 12, H: 10},
			},
			panels.NameByClusterOverTime(datasource),
			panels.NameClusterChurnOverTime(datasource),
			panels.NameByClusterTable(datasource),
		),

		// Exact counts from Thanos storage
		dashboard.AddPanelGroup("Namespace Cardinality in $cluster (Exact Count)",
			panelgroup.PanelsPerLine(2),
			panels.NameByNamespaceOverTime(datasource),
			panels.NameByNamespaceTable(datasource),
		),

		dashboard.AddPanelGroup("Pod Cardinality in $namespace (Exact Count)",
			panelgroup.PanelsPerLine(2),
			panels.NameByPodOverTime(datasource),
			panels.NameByPodTable(datasource),
		),

		dashboard.AddPanelGroup("Raw Time Series in Pod $pod",
			panelgroup.PanelsPerLine(1),
			panels.NameRawTimeseriesTable(datasource),
		),
	)
}
