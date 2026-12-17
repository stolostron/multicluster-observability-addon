package acm

import (
	"encoding/json"
	"fmt"

	"github.com/perses/community-mixins/pkg/dashboards"
	commonSdk "github.com/perses/perses/go-sdk/common"
	"github.com/perses/perses/go-sdk/panel"
	panelgroup "github.com/perses/perses/go-sdk/panel-group"
	markdownPanel "github.com/perses/plugins/markdown/sdk/go"
	"github.com/perses/plugins/prometheus/sdk/go/query"
	statPanel "github.com/perses/plugins/statchart/sdk/go"
	tablePanel "github.com/perses/plugins/table/sdk/go"
	timeSeriesPanel "github.com/perses/plugins/timeserieschart/sdk/go"
	"github.com/prometheus/prometheus/promql/parser"
	dl "github.com/stolostron/multicluster-observability-addon/pkg/perses/panels/datalinks"
)

const (
	cardinalityClusterDashboard = "acm-metrics-cardinality-cluster"
	cardinalityNameDashboard    = "acm-metrics-cardinality-name"
)

func addCardinalityQuery(datasourceName string, expr parser.Expr, opts ...query.Option) panel.Option {
	allOpts := append([]query.Option{dashboards.AddQueryDataSource(datasourceName)}, opts...)
	return panel.AddQuery(query.PromQL(expr.Pretty(0), allOpts...))
}

// churnThresholds follows the metrics-inspector guidance: below 10% is
// normal, 10-30% is elevated, above 30% is aggressive series turnover.
var churnThresholds = commonSdk.Thresholds{
	DefaultColor: "green",
	Mode:         commonSdk.AbsoluteMode,
	Steps: []commonSdk.StepOption{
		{Value: 0.1, Color: "orange"},
		{Value: 0.3, Color: "red"},
	},
}

func cardinalityStatOptions(threshold float64) panel.Option {
	return statPanel.Chart(
		statPanel.Calculation("last-number"),
		statPanel.Thresholds(commonSdk.Thresholds{
			DefaultColor: "green",
			Mode:         commonSdk.AbsoluteMode,
			Steps: []commonSdk.StepOption{
				{Value: threshold, Color: "red"},
			},
		}),
	)
}

func cardinalityValueStatOptions() panel.Option {
	return statPanel.Chart(
		statPanel.Calculation("last-number"),
		statPanel.Format(commonSdk.Format{Unit: &dashboards.DecimalUnit, ShortValues: true}),
		statPanel.WithSparkline(statPanel.Sparkline{}),
	)
}

func churnStatOptions() panel.Option {
	return statPanel.Chart(
		statPanel.Calculation("last-number"),
		statPanel.Format(commonSdk.Format{Unit: &dashboards.PercentDecimalUnit, DecimalPlaces: 2}),
		statPanel.Thresholds(churnThresholds),
	)
}

// timeSeriesChartFromZero builds a TimeSeriesChart whose y-axis starts at 0.
// The SDK tags YAxis.Min with omitempty, so Min: 0 is never serialized and
// Perses then starts the axis slightly below the lowest value, which
// exaggerates small variations of large values such as series counts.
func timeSeriesChartFromZero(opts ...timeSeriesPanel.Option) panel.Option {
	return func(builder *panel.Builder) error {
		if err := timeSeriesPanel.Chart(opts...)(builder); err != nil {
			return err
		}
		raw, err := json.Marshal(builder.Spec.Plugin.Spec)
		if err != nil {
			return fmt.Errorf("failed to marshal time series spec: %w", err)
		}
		var spec map[string]any
		if err := json.Unmarshal(raw, &spec); err != nil {
			return fmt.Errorf("failed to unmarshal time series spec: %w", err)
		}
		yAxis, _ := spec["yAxis"].(map[string]any)
		if yAxis == nil {
			yAxis = map[string]any{}
		}
		yAxis["min"] = 0
		spec["yAxis"] = yAxis
		builder.Spec.Plugin.Spec = spec
		return nil
	}
}

func listLegend() timeSeriesPanel.Option {
	return timeSeriesPanel.WithLegend(timeSeriesPanel.Legend{
		Mode:     timeSeriesPanel.ListMode,
		Position: timeSeriesPanel.BottomPosition,
	})
}

func tableLegend(values ...commonSdk.Calculation) timeSeriesPanel.Option {
	return timeSeriesPanel.WithLegend(timeSeriesPanel.Legend{
		Mode:     timeSeriesPanel.TableMode,
		Position: timeSeriesPanel.BottomPosition,
		Values:   values,
	})
}

func lineVisual(areaOpacity float64) timeSeriesPanel.Option {
	return timeSeriesPanel.WithVisual(timeSeriesPanel.Visual{
		Display:     "line",
		Palette:     &timeSeriesPanel.Palette{Mode: timeSeriesPanel.AutoMode},
		LineWidth:   1,
		AreaOpacity: areaOpacity,
	})
}

// fixedColors pins the color of each query, in query order.
func fixedColors(colors ...string) timeSeriesPanel.Option {
	settings := make([]timeSeriesPanel.QuerySettingsItem, 0, len(colors))
	for i, color := range colors {
		settings = append(settings, timeSeriesPanel.QuerySettingsItem{
			QueryIndex: uint(i),
			ColorMode:  timeSeriesPanel.FixedMode,
			ColorValue: color,
		})
	}
	return timeSeriesPanel.WithQuerySettings(settings)
}

// cardinalityTimeSeriesOptions renders series counts as lines from 0 with a
// list legend. Extra options override these defaults.
func cardinalityTimeSeriesOptions(extra ...timeSeriesPanel.Option) panel.Option {
	return timeSeriesChartFromZero(append([]timeSeriesPanel.Option{
		listLegend(),
		timeSeriesPanel.WithYAxis(timeSeriesPanel.YAxis{
			Format: &commonSdk.Format{Unit: &dashboards.DecimalUnit, ShortValues: true},
		}),
		lineVisual(0),
	}, extra...)...)
}

// churnTimeSeriesOptions renders churn ratios on a fixed 0-100% axis so that
// panels can be compared against the 10% and 30% guidance at a glance.
func churnTimeSeriesOptions(extra ...timeSeriesPanel.Option) panel.Option {
	return timeSeriesChartFromZero(append([]timeSeriesPanel.Option{
		listLegend(),
		timeSeriesPanel.WithYAxis(timeSeriesPanel.YAxis{
			Format: &commonSdk.Format{Unit: &dashboards.PercentDecimalUnit, DecimalPlaces: 2},
			Max:    1,
		}),
		lineVisual(0.1),
	}, extra...)...)
}

func cardinalityTableOptions() panel.Option {
	return tablePanel.Table(tablePanel.WithDensity("compact"))
}

// Shared table column helpers. When several queries are merged in one table,
// Perses names their value columns "value #<query index>" (1-based).

func hiddenTimestampColumn() tablePanel.ColumnSettings {
	return tablePanel.ColumnSettings{Name: "timestamp", Hide: true}
}

func cardinalityValueColumn(name, header string) tablePanel.ColumnSettings {
	return tablePanel.ColumnSettings{
		Name:          name,
		Header:        header,
		Align:         tablePanel.RightAlign,
		EnableSorting: true,
		Sort:          tablePanel.DescSort,
		Format:        &commonSdk.Format{Unit: &dashboards.DecimalUnit, DecimalPlaces: 0},
	}
}

func percentColumn(name, header string) tablePanel.ColumnSettings {
	return tablePanel.ColumnSettings{
		Name:          name,
		Header:        header,
		Align:         tablePanel.RightAlign,
		EnableSorting: true,
		Format:        &commonSdk.Format{Unit: &dashboards.PercentDecimalUnit, DecimalPlaces: 2},
	}
}

func mergeAndJoinBy(column string) tablePanel.Option {
	return tablePanel.Transform([]commonSdk.Transform{
		{Kind: commonSdk.MergeSeriesKind, Spec: commonSdk.MergeSeriesSpec{}},
		{Kind: commonSdk.JoinByColumValueKind, Spec: commonSdk.JoinByColumnValueSpec{Columns: []string{column}}},
	})
}

// Overview - Dashboard Guide

const cardinalityGuideText = `### Managing Monitoring Cardinality

This dashboard helps you visualize the metric cardinality and series churn ingested from all managed clusters. Understanding and controlling cardinality is crucial, as the number of unique series directly correlates with the CPU, memory, and storage resources required by the Thanos monitoring platform.

#### Important: Dashboard Prerequisites

The data comes from the ` + "`observability-metrics-inspector`" + ` hub service, enabled through ` + "`spec.capabilities.platform.metrics.inspector.enabled`" + ` in the MultiClusterObservability resource. It estimates cardinality and churn continuously over a **15-minute sliding window** using HyperLogLog sketches (about ±1.6% error) and pushes the results to Thanos every 60 seconds as ` + "`cardinality_estimate`" + ` and ` + "`cardinality_churn_ratio`" + `. Expect about 10 minutes of warm-up before the first values appear.

#### What is Cardinality & Churn?

* **Cardinality:** The total number of unique **time series** active over the 15-minute window. A time series is a unique combination of a **metric name** and its descriptive **labels**. Adding a label with thousands of unique values (like a request_id) causes a "cardinality explosion".
* **Series Churn:** The proportion of newly created or short-lived series entering the window relative to all active series. High churn puts pressure on the TSDB head block, index compaction, and memory even when standing cardinality looks stable:
  * **< 10%:** Typical steady-state operation.
  * **10% – 30%:** Moderate turnover, common during rolling deployments, CronJobs, or autoscaling.
  * **> 30%:** Aggressive turnover, often caused by ephemeral labels such as UUIDs, pod hashes, or timestamps.
  * Right-sizing recording rules (` + "`acm_rs:*`" + `, ` + "`acm_rs_vm:*`" + `) are excluded from churn by default. Other recording rules evaluated every 7.5 minutes or less often may report elevated churn.

#### How to Use These Dashboards

1. **Fleet Overview:** Check the total fleet cardinality and the peak cluster churn.
2. **Anomalies & Churn Triage:** Clusters and metrics whose cardinality exceeds the fleet average by more than three standard deviations, and the clusters with the highest churn.
3. **Cluster Cardinality:** Series received from each managed cluster with its 7-day trend. Click a cluster to drill down by namespace and pod.
4. **Metric Cardinality:** The highest-cardinality metrics across all clusters. Click a metric to drill down by cluster, namespace, and pod.

#### 15m Estimate vs. Exact Count

This overview only shows **15m estimates** computed at ingress. The drill-down dashboards also show **exact counts** queried from Thanos storage. The two do not add up 1:1: the estimate counts HA replica streams separately and keeps short-lived series seen during the window, while the exact count reflects deduplicated series present at a single point in time. Hub-generated series, such as Thanos Ruler recording rules, only appear in the exact counts.

#### Best Practices for Reducing Cardinality

* **Federate aggregated metrics:** Pre-aggregate data with recording rules on managed clusters and only forward the results.
* **Be selective:** Only forward metrics that are essential for global dashboards and alerting.
* **Drop unneeded labels:** Discard volatile labels like pod, instance, or pod_uuid when writing recording rules.`

func CardinalityDashboardGuide() panelgroup.Option {
	return panelgroup.AddPanel("Dashboard Guide",
		markdownPanel.Markdown(cardinalityGuideText),
	)
}

// Overview - Fleet

func FleetTotalCardinality(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Total Fleet Cardinality (15m)",
		panel.Description("Total unique time series active across all managed clusters in the 15-minute sliding window, estimated at ingress."),
		cardinalityValueStatOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["FleetTotalCardinality"]),
	)
}

func MonitoredClusters(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Monitored Clusters",
		panel.Description("Number of managed clusters reporting cardinality estimates to the hub."),
		statPanel.Chart(statPanel.Calculation("last-number")),
		addCardinalityQuery(datasourceName, CardinalityQueries["MonitoredClusters"]),
	)
}

func PeakClusterChurn(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Peak Cluster Churn (15m)",
		panel.Description("Highest series churn ratio among managed clusters over the 15-minute sliding window. Above 10% is elevated, above 30% is high."),
		churnStatOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["PeakClusterChurn"]),
	)
}

func ClusterOutliersCount(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Cluster Outliers (>3σ)",
		panel.Description("Number of managed clusters whose cardinality exceeds the fleet average by more than three standard deviations."),
		cardinalityStatOptions(1),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterOutliersCount"]),
	)
}

func MetricOutliersCount(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Metric Outliers (>3σ)",
		panel.Description("Number of metrics whose cardinality across all clusters exceeds the average by more than three standard deviations."),
		cardinalityStatOptions(1),
		addCardinalityQuery(datasourceName, CardinalityQueries["MetricOutliersCount"]),
	)
}

func FleetTotalCardinalityOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Fleet Total Cardinality Over Time (15m)",
		panel.Description("Total unique time series received across all managed clusters, smoothed with a 10-minute moving average."),
		cardinalityTimeSeriesOptions(
			tableLegend(commonSdk.LastNumberCalculation, commonSdk.MaxCalculation),
			lineVisual(0.1),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["FleetTotalCardinalityOverTime"],
			query.SeriesNameFormat("Total Cardinality"),
		),
	)
}

func FleetChurnOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Fleet Series Churn Over Time (15m)",
		panel.Description("Worst cluster churn and the cardinality-weighted average churn of the fleet, smoothed with a 5-minute moving average."),
		churnTimeSeriesOptions(
			tableLegend(commonSdk.LastNumberCalculation, commonSdk.MaxCalculation),
			fixedColors("#F2495C", "#5794F2"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["PeakClusterChurnOverTime"],
			query.SeriesNameFormat("Peak Cluster Churn"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["FleetWeightedChurnOverTime"],
			query.SeriesNameFormat("Fleet Weighted Average Churn"),
		),
	)
}

// Overview - Anomalies & Churn Triage

func clusterLinkColumn() tablePanel.ColumnSettings {
	return tablePanel.ColumnSettings{
		Name:     "cluster",
		Header:   "Cluster",
		DataLink: dl.NewTableLinkNewTab(cardinalityClusterDashboard, "cluster", "Drill down"),
	}
}

func metricNameLinkColumn() tablePanel.ColumnSettings {
	return tablePanel.ColumnSettings{
		Name:     "metric_name",
		Header:   "Metric Name",
		DataLink: dl.NewTableLinkNewTab(cardinalityNameDashboard, "metric_name", "Drill down"),
	}
}

func ClusterOutliersTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Outlier Clusters (>3σ)",
		panel.Description("Managed clusters whose cardinality exceeds the fleet average by more than three standard deviations. No data means no outliers."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				clusterLinkColumn(),
				cardinalityValueColumn("value", "Cardinality"),
			}),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterOutliersTable"]),
	)
}

func MetricOutliersTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Outlier Metrics (>3σ)",
		panel.Description("Metrics whose cardinality across all clusters exceeds the average by more than three standard deviations. No data means no outliers."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				metricNameLinkColumn(),
				cardinalityValueColumn("value", "Cardinality"),
			}),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["MetricOutliersTable"]),
	)
}

func TopChurningClustersTable(datasourceName string) panelgroup.Option {
	churn := percentColumn("value", "Churn")
	churn.Sort = tablePanel.DescSort
	return panelgroup.AddPanel("Top Churning Clusters (15m)",
		panel.Description("Clusters with the highest series churn ratio. High churn indicates short-lived pods, rapid restarts, or ephemeral labels."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				clusterLinkColumn(),
				churn,
			}),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["TopChurningClusters"]),
	)
}

// Overview - Cluster Cardinality section

func ClusterCardinalityOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Cluster Cardinality Over Time (15m)",
		panel.Description("Top 8 clusters by series received over the 15-minute sliding window."),
		cardinalityTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterCardinalityOverTime"],
			query.SeriesNameFormat("{{cluster}}"),
		),
	)
}

func ClusterCardinalityTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Cluster Cardinality & Trends (15m)",
		panel.Description("Current 15-minute cardinality per cluster, its share of the fleet, its change over the last 7 days, and its peak churn."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				clusterLinkColumn(),
				cardinalityValueColumn("value #1", "Cardinality"),
				percentColumn("value #2", "% of Fleet"),
				percentColumn("value #3", "7d Trend"),
				percentColumn("value #4", "Churn"),
			}),
			mergeAndJoinBy("cluster"),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterCardinalityNow"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterCardinalityShare"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterCardinality7dTrend"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterChurnNow"]),
	)
}

// Overview - Metric Cardinality section

func MetricCardinalityOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Metric Cardinality Over Time (15m)",
		panel.Description("Top 8 metrics by series received across all clusters over the 15-minute sliding window."),
		cardinalityTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["MetricCardinalityOverTime"],
			query.SeriesNameFormat("{{metric_name}}"),
		),
	)
}

func MetricCardinalityTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Metric Cardinality & Trends (15m)",
		panel.Description("Current 15-minute cardinality per metric across all clusters, its share of the fleet, its change over the last 7 days, and its peak churn."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				metricNameLinkColumn(),
				cardinalityValueColumn("value #1", "Cardinality"),
				percentColumn("value #2", "% of Fleet"),
				percentColumn("value #3", "7d Trend"),
				percentColumn("value #4", "Churn"),
			}),
			mergeAndJoinBy("metric_name"),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["MetricCardinalityNow"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["MetricCardinalityShare"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["MetricCardinality7dTrend"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["MetricChurnNow"]),
	)
}
