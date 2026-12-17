package acm

import (
	"github.com/perses/perses/go-sdk/panel"
	panelgroup "github.com/perses/perses/go-sdk/panel-group"
	markdownPanel "github.com/perses/plugins/markdown/sdk/go"
	"github.com/perses/plugins/prometheus/sdk/go/query"
	tablePanel "github.com/perses/plugins/table/sdk/go"
	dl "github.com/stolostron/multicluster-observability-addon/pkg/perses/panels/datalinks"
)

const hubGeneratedNote = " Hub-generated series, such as Thanos Ruler recording rules and alerts, are not received from managed clusters and only appear in the exact counts below."

// Name Dashboard - Guide

const cardinalityNameGuideText = `### Metric Cardinality Drill-Down

This dashboard shows how the series of **$metric_name** are distributed across clusters, namespaces, and pods.

* **15m Estimate:** HyperLogLog count (about ±1.6%) and churn ratio of the series received for the metric from each cluster over a 15-minute sliding window, computed by the ` + "`observability-metrics-inspector`" + ` service. Clusters sending fewer than 25 series of the metric are not tracked.
* **Exact Count:** Deterministic count of the series stored in Thanos for the selected cluster, namespace, or pod at a single point in time.

Hub-generated series, such as Thanos Ruler recording rules and alerts, are not received from managed clusters: they only appear in the exact counts. Right-sizing recording rules (` + "`acm_rs:*`" + `, ` + "`acm_rs_vm:*`" + `) are excluded from churn by default.

#### How to Drill Down

1. **Cluster:** Review which clusters send the most series of the metric and their churn, then click a cluster to set the **cluster** variable.
2. **Namespace:** Inspect the exact series count of each namespace in that cluster, then click a namespace to set the **namespace** variable.
3. **Pod:** Inspect the series count of each pod and its raw label sets.`

func CardinalityNameGuide() panelgroup.Option {
	return panelgroup.AddPanel("Dashboard Guide",
		markdownPanel.Markdown(cardinalityNameGuideText),
	)
}

// Name Dashboard - Cluster estimates for metric

func NameByClusterOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Cluster Cardinality Over Time",
		panel.Description(estimateDescription+hubGeneratedNote),
		cardinalityTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByClusterOverTime"],
			query.SeriesNameFormat("{{cluster}}"),
		),
	)
}

func NameClusterChurnOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Cluster Churn Over Time",
		panel.Description("Series churn ratio of $metric_name for the top 8 clusters over the 15-minute sliding window. Above 10% is elevated, above 30% is high."),
		churnTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameClusterChurnOverTime"],
			query.SeriesNameFormat("{{cluster}}"),
		),
	)
}

func NameByClusterTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Current Cluster Cardinality & Churn",
		panel.Description("Series of $metric_name received per cluster over the current 15-minute window, with its share of the fleet and its churn. Click a cluster to drill down into the exact namespace counts."+hubGeneratedNote),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				{
					Name:   "cluster",
					Header: "Cluster",
					DataLink: &tablePanel.DataLink{
						URL:   dl.DashboardURL(cardinalityNameDashboard, dl.StaticParam("metric_name", "$metric_name"), dl.FieldParam("cluster", "cluster")),
						Title: "Drill down",
					},
				},
				cardinalityValueColumn("value #1", "Cardinality"),
				percentColumn("value #2", "% of Total"),
				percentColumn("value #3", "Churn"),
			}),
			mergeAndJoinBy("cluster"),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByClusterTable"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByClusterShare"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByClusterChurn"]),
	)
}

// Name Dashboard - By Namespace

func NameByNamespaceOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Namespace Cardinality Over Time",
		panel.Description(exactCountDescription),
		cardinalityTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByNamespaceOverTime"],
			query.SeriesNameFormat("{{namespace}}"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameNonNamespacedOverTime"],
			query.SeriesNameFormat("Non Namespaced"),
		),
	)
}

func NameByNamespaceTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Current Namespace Cardinality",
		panel.Description("Series of $metric_name stored per namespace in cluster $cluster. Click a namespace to drill down into its pods."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				{
					Name:   "namespace",
					Header: "Namespace",
					DataLink: &tablePanel.DataLink{
						URL:   dl.DashboardURL(cardinalityNameDashboard, dl.StaticParam("metric_name", "$metric_name"), dl.StaticParam("cluster", "$cluster"), dl.FieldParam("namespace", "namespace")),
						Title: "Drill down",
					},
				},
				cardinalityValueColumn("value #1", "Cardinality"),
				percentColumn("value #2", "% of Total"),
			}),
			mergeAndJoinBy("namespace"),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByNamespaceTable"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByNamespaceShare"]),
	)
}

// Name Dashboard - By Pod

func NameByPodOverTime(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Pod Cardinality Over Time",
		panel.Description(exactCountDescription),
		cardinalityTimeSeriesOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByPodOverTime"],
			query.SeriesNameFormat("{{pod}}"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameNoPodOverTime"],
			query.SeriesNameFormat("No Pod"),
		),
	)
}

func NameByPodTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Current Pod Cardinality",
		panel.Description("Series of $metric_name stored per pod in namespace $namespace. Click a pod to inspect its raw series."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				{
					Name:   "pod",
					Header: "Pod",
					DataLink: &tablePanel.DataLink{
						URL:   dl.DashboardURL(cardinalityNameDashboard, dl.StaticParam("metric_name", "$metric_name"), dl.StaticParam("cluster", "$cluster"), dl.StaticParam("namespace", "$namespace"), dl.FieldParam("pod", "pod")),
						Title: "Drill down",
					},
				},
				cardinalityValueColumn("value #1", "Cardinality"),
				percentColumn("value #2", "% of Total"),
			}),
			mergeAndJoinBy("pod"),
			tablePanel.WithDensity("compact"),
		),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByPodTable"]),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameByPodShare"]),
	)
}

// Name Dashboard - Raw Timeseries

func NameRawTimeseriesTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Raw Time Series",
		panel.Description("Individual series currently stored for $metric_name in pod $pod (first 100)."),
		cardinalityTableOptions(),
		addCardinalityQuery(datasourceName, CardinalityQueries["NameRawTimeseries"]),
	)
}
