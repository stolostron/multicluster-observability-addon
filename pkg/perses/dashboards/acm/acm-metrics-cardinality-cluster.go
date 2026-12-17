package acm

import (
	"github.com/perses/perses/go-sdk/dashboard"
	panelgroup "github.com/perses/perses/go-sdk/panel-group"
	panels "github.com/stolostron/multicluster-observability-addon/pkg/perses/panels/acm"
)

func BuildACMMetricsCardinalityCluster(project string, datasource string, _ string) (dashboard.Builder, error) {
	return dashboard.New("acm-metrics-cardinality-cluster",
		dashboard.ProjectName(project),
		dashboard.Name("Metrics Cardinality / Cluster / Namespace / Pod"),

		// Variables: cluster → namespace → pod → metric_name
		GetCardinalityClusterVariable(datasource),
		GetCardinalityNamespaceVariable(datasource),
		GetCardinalityPodVariable(datasource),
		GetCardinalityPodMetricVariable(datasource),

		AddCustomPanelGroupCollapsed("Dashboard Guide (Click to Expand)",
			[]GridItem{
				{X: 0, Y: 0, W: 24, H: 9},
			},
			panels.CardinalityClusterGuide(),
		),

		// 15m estimates from the metrics inspector
		AddCustomPanelGroup("Namespace Cardinality & Churn in $cluster (15m Estimate)",
			[]GridItem{
				{X: 0, Y: 0, W: 24, H: 8},
				{X: 0, Y: 8, W: 12, H: 10},
				{X: 12, Y: 8, W: 12, H: 10},
			},
			panels.ClusterByNamespaceOverTime(datasource),
			panels.ClusterNamespaceChurnOverTime(datasource),
			panels.ClusterByNamespaceTable(datasource),
		),

		// Exact counts from Thanos storage
		dashboard.AddPanelGroup("Pod Cardinality in $namespace (Exact Count)",
			panelgroup.PanelsPerLine(2),
			panels.ClusterByPodOverTime(datasource),
			panels.ClusterByPodTable(datasource),
		),

		dashboard.AddPanelGroup("Metric Cardinality in Pod $pod (Exact Count)",
			panelgroup.PanelsPerLine(2),
			panels.ClusterInPodOverTime(datasource),
			panels.ClusterInPodTable(datasource),
		),

		dashboard.AddPanelGroup("Raw Time Series for $metric_name",
			panelgroup.PanelsPerLine(1),
			panels.ClusterRawTimeseriesTable(datasource),
		),
	)
}
