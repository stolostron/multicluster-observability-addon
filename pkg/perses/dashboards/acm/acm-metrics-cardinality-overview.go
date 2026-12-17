package acm

import (
	"github.com/perses/perses/go-sdk/dashboard"
	panels "github.com/stolostron/multicluster-observability-addon/pkg/perses/panels/acm"
)

func BuildACMMetricsCardinalityOverview(project string, datasource string, _ string) (dashboard.Builder, error) {
	return dashboard.New("acm-metrics-cardinality-overview",
		dashboard.ProjectName(project),
		dashboard.Name("Metrics Cardinality Overview"),

		AddCustomPanelGroupCollapsed("Dashboard Guide (Click to Expand)",
			[]GridItem{
				{X: 0, Y: 0, W: 24, H: 14},
			},
			panels.CardinalityDashboardGuide(),
		),

		AddCustomPanelGroup("Fleet Overview",
			[]GridItem{
				{X: 0, Y: 0, W: 5, H: 4},
				{X: 5, Y: 0, W: 4, H: 4},
				{X: 9, Y: 0, W: 5, H: 4},
				{X: 14, Y: 0, W: 5, H: 4},
				{X: 19, Y: 0, W: 5, H: 4},
				{X: 0, Y: 4, W: 12, H: 8},
				{X: 12, Y: 4, W: 12, H: 8},
			},
			panels.FleetTotalCardinality(datasource),
			panels.MonitoredClusters(datasource),
			panels.PeakClusterChurn(datasource),
			panels.ClusterOutliersCount(datasource),
			panels.MetricOutliersCount(datasource),
			panels.FleetTotalCardinalityOverTime(datasource),
			panels.FleetChurnOverTime(datasource),
		),

		AddCustomPanelGroup("Anomalies & Churn Triage",
			[]GridItem{
				{X: 0, Y: 0, W: 8, H: 8},
				{X: 8, Y: 0, W: 8, H: 8},
				{X: 16, Y: 0, W: 8, H: 8},
			},
			panels.ClusterOutliersTable(datasource),
			panels.MetricOutliersTable(datasource),
			panels.TopChurningClustersTable(datasource),
		),

		AddCustomPanelGroup("Cluster Cardinality",
			[]GridItem{
				{X: 0, Y: 0, W: 10, H: 12},
				{X: 10, Y: 0, W: 14, H: 12},
			},
			panels.ClusterCardinalityOverTime(datasource),
			panels.ClusterCardinalityTable(datasource),
		),

		AddCustomPanelGroup("Metric Cardinality",
			[]GridItem{
				{X: 0, Y: 0, W: 10, H: 12},
				{X: 10, Y: 0, W: 14, H: 12},
			},
			panels.MetricCardinalityOverTime(datasource),
			panels.MetricCardinalityTable(datasource),
		),
	)
}
