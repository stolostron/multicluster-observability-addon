package acm

import (
	"github.com/perses/perses/go-sdk/panel"
	panelgroup "github.com/perses/perses/go-sdk/panel-group"
	markdownPanel "github.com/perses/plugins/markdown/sdk/go"
	"github.com/perses/plugins/prometheus/sdk/go/query"
	tablePanel "github.com/perses/plugins/table/sdk/go"
	dl "github.com/stolostron/multicluster-observability-addon/pkg/perses/panels/datalinks"
)

const estimateDescription = "15m estimate computed at ingress by the metrics inspector over a 15-minute sliding window, before HA deduplication and relabeling. It naturally differs from the exact counts queried from storage below."

const exactCountDescription = "Exact count of the series currently stored in Thanos at the evaluated time."

// Cluster Dashboard - Guide

const cardinalityClusterGuideText = `### Cluster Cardinality Drill-Down

This dashboard combines ingress estimates with exact storage counts to find the namespaces and pods with the highest cardinality in **$cluster**.

* **15m Estimate:** HyperLogLog count (about ±1.6%) and churn ratio of the series received from the cluster over a 15-minute sliding window, computed by the ` + "`observability-metrics-inspector`" + ` service. Namespaces with fewer than 25 series are not tracked.
* **Exact Count:** Deterministic count of the series stored in Thanos for the selected namespace or pod at a single point in time. It differs from the estimate because of HA deduplication, short-lived series, and hub-generated series.

#### How to Drill Down

1. **Namespace:** Review namespace cardinality and churn, then click a namespace to set the **namespace** variable.
2. **Pod:** Inspect the exact series count of each pod in that namespace, then click a pod to set the **pod** variable.
3. **Metric:** Find the metrics and raw label sets that contribute the most series in that pod.`

func CardinalityClusterGuide() panelgroup.Option {
	return panelgroup.AddPanel("Dashboard Guide",
		markdownPanel.Markdown(cardinalityClusterGuideText),
	)
}

// Cluster Dashboard - Namespace estimates

func ClusterByNamespaceOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Namespace Cardinality Over Time",
		panel.Description(estimateDescription),
		cardinalityTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterByNamespaceOverTime"],
			query.SeriesNameFormat("{{namespace}}"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterNonNamespacedOverTime"],
			query.SeriesNameFormat("Non Namespaced"),
		),
	)
}

func ClusterNamespaceChurnOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Namespace Churn Over Time",
		panel.Description("Series churn ratio of the top 8 namespaces over the 15-minute sliding window. Above 10% is elevated, above 30% is high."),
		churnTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterNamespaceChurnOverTime"],
			query.SeriesNameFormat("{{namespace}}"),
		),
	)
}

func ClusterByNamespaceTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Current Namespace Cardinality & Churn",
		panel.Description("Series received per namespace over the current 15-minute window, with its share of the cluster and its churn. Click a namespace to drill down into the exact pod counts."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				{
					Name:   "namespace",
					Header: "Namespace",
					DataLink: &tablePanel.DataLink{
						URL:   dl.DashboardURL(cardinalityClusterDashboard, dl.StaticParam("cluster", "$cluster"), dl.FieldParam("namespace", "namespace")),
						Title: "Drill down",
					},
				},
				cardinalityValueColumn("value #1", "Cardinality"),
				percentColumn("value #2", "% of Total"),
				percentColumn("value #3", "Churn"),
			}),
			mergeAndJoinBy("namespace"),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterByNamespaceTable"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterByNamespaceShare"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterByNamespaceChurn"]),
	)
}

// Cluster Dashboard - By Pod

func ClusterByPodOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Pod Cardinality Over Time",
		panel.Description(exactCountDescription),
		cardinalityTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterByPodOverTime"],
			query.SeriesNameFormat("{{pod}}"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterNoPodOverTime"],
			query.SeriesNameFormat("No Pod"),
		),
	)
}

func ClusterByPodTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Current Pod Cardinality",
		panel.Description("Series stored per pod in namespace $namespace. Click a pod to drill down into its metrics."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				{
					Name:   "pod",
					Header: "Pod",
					DataLink: &tablePanel.DataLink{
						URL:   dl.DashboardURL(cardinalityClusterDashboard, dl.StaticParam("cluster", "$cluster"), dl.StaticParam("namespace", "$namespace"), dl.FieldParam("pod", "pod")),
						Title: "Drill down",
					},
				},
				cardinalityValueColumn("value #1", "Cardinality"),
				percentColumn("value #2", "% of Total"),
			}),
			mergeAndJoinBy("pod"),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterByPodTable"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterByPodShare"]),
	)
}

// Cluster Dashboard - In Pod (by metric name)

func ClusterInPodOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Metric Cardinality Over Time",
		panel.Description(exactCountDescription),
		cardinalityTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterInPodOverTime"],
			query.SeriesNameFormat("{{metric_name}}"),
		),
	)
}

func ClusterInPodTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Current Metric Cardinality",
		panel.Description("Series stored for pod $pod, grouped by metric name. Click a metric to inspect its raw series."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				{
					Name:   "metric_name",
					Header: "Metric Name",
					DataLink: &tablePanel.DataLink{
						URL:   dl.DashboardURL(cardinalityClusterDashboard, dl.StaticParam("cluster", "$cluster"), dl.StaticParam("namespace", "$namespace"), dl.StaticParam("pod", "$pod"), dl.FieldParam("metric_name", "metric_name")),
						Title: "Drill down",
					},
				},
				cardinalityValueColumn("value #1", "Cardinality"),
				percentColumn("value #2", "% of Total"),
			}),
			mergeAndJoinBy("metric_name"),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterInPodTable"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterInPodShare"]),
	)
}

// Cluster Dashboard - Raw Timeseries

func ClusterRawTimeseriesTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Raw Time Series",
		panel.Description("Individual series currently stored for $metric_name in pod $pod (first 100)."),
		cardinalityTableOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["ClusterRawTimeseries"]),
	)
}
