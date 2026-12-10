// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rightsizing

import (
	"fmt"

	"github.com/perses/community-mixins/pkg/dashboards"
	commonSdk "github.com/perses/perses/go-sdk/common"
	"github.com/perses/perses/go-sdk/link"
	"github.com/perses/perses/go-sdk/panel"
	panelgroup "github.com/perses/perses/go-sdk/panel-group"
	markdownPanel "github.com/perses/plugins/markdown/sdk/go"
	"github.com/perses/plugins/prometheus/sdk/go/query"
	tablePanel "github.com/perses/plugins/table/sdk/go"
	timeSeriesPanel "github.com/perses/plugins/timeserieschart/sdk/go"
)

const (
	cpuSelector = `cluster="$cluster", profile="$cpu_profile", namespace=~"$namespace"`
	memSelector = `cluster="$cluster", profile="$memory_profile", namespace=~"$namespace"`
	// Detail selectors use =~ so a single selected value still matches.
	wlCPUDetail = `cluster="$cluster", profile="$cpu_profile", namespace=~"$namespace", workload=~"$workload", workload_type=~"$workload_type"`
	wlMemDetail = `cluster="$cluster", profile="$memory_profile", namespace=~"$namespace", workload=~"$workload", workload_type=~"$workload_type"`
	// cpuCoreDecimals keeps sub-0.005 core values visible. Two places rounds them to 0.00.
	cpuCoreDecimals = 4
	podStatBy       = "cluster, profile, namespace, pod, workload, workload_type"
	wlStatBy        = "cluster, profile, namespace, workload, workload_type"
)

// workloadDataLink returns a DataLink that navigates from the workload overview
// table to the workload detail dashboard, forwarding the current variable state.
func workloadDataLink(project, title string) *DataLink {
	return &DataLink{
		OpenNewTab: false,
		Title:      title,
		URL: fmt.Sprintf(
			"/monitoring/v2/dashboards/view?dashboard=acm-rs-workload-detail&project=%s"+
				"&var-cluster=$cluster"+
				"&var-namespace=${__data.fields[\"namespace\"]}"+
				"&var-workload=${__data.fields[\"workload\"]}"+
				"&var-workload_type=${__data.fields[\"workload_type\"]}"+
				"&var-days=$days&var-cpu_profile=$cpu_profile&var-memory_profile=$memory_profile&start=$__range",
			project,
		),
	}
}

// podDataLink returns a DataLink that navigates from the pod overview table
// to the pod detail dashboard.
func podDataLink(project, title string) *DataLink {
	return &DataLink{OpenNewTab: false, Title: title, URL: fmt.Sprintf(
		"/monitoring/v2/dashboards/view?dashboard=acm-rs-pod-detail&project=%s&var-cluster=$cluster&var-namespace=${__data.fields[\"namespace\"]}&var-pod=${__data.fields[\"pod\"]}&var-days=$days&var-cpu_profile=$cpu_profile&var-memory_profile=$memory_profile&start=$__range", project)}
}

// wlStatWindow builds a cluster-level subquery for overview stat panels.
// Stats sum across all workloads/pods in the cluster, so a subquery is needed.
// Pinned with @ end() so every step of the StatChart range query evaluates at the
// range end, like the instant queries of the Table panels, and the stat totals
// match the table rows (see runningVMFilterAtEnd in vm-panels.go).
func wlStatWindow(metric, selector string) string {
	return fmt.Sprintf(`max_over_time(sum by (cluster)(%s{%s})[$days:] @ end())`, metric, selector)
}

// wlTable builds a per-entity range-vector query for table cells.
// Tables pin cluster and profile, so each by-group has a single series;
// the simpler range-selector form avoids the subquery cost.
func wlTable(metric, selector, by string) string {
	return fmt.Sprintf(`max by (%s) (max_over_time(%s{%s}[$days]))`, by, metric, selector)
}

// wlStatUtil computes a utilization ratio (usage / request) for a stat panel.
func wlStatUtil(usageMetric, requestMetric, selector string) string {
	return wlStatWindow(usageMetric, selector) + " / " + wlStatWindow(requestMetric, selector)
}

// wlTableUtil computes a utilization ratio (usage / request) for a table cell.
func wlTableUtil(usageMetric, requestMetric, selector, by string) string {
	return wlTable(usageMetric, selector, by) + " / " + wlTable(requestMetric, selector, by)
}

// wlSignal matches an identity whose usage, request, or recommendation is above zero.
func wlSignal(usage, request, rec, selector, by string) string {
	return fmt.Sprintf(`((%s) > 0) or ((%s) > 0) or ((%s) > 0)`,
		wlTable(usage, selector, by), wlTable(request, selector, by), wlTable(rec, selector, by))
}

// wlShown returns a table value only when that identity has something to act on.
// A zero sample is kept when another of usage, request, or recommendation is above zero.
func wlShown(metric, usage, request, rec, selector, by string) string {
	base := wlTable(metric, selector, by)
	return fmt.Sprintf(`((%s) > 0) or ((%s) and on (%s) (%s))`, base, base, by, wlSignal(usage, request, rec, selector, by))
}

// wlShownIf keeps a joined column, such as limit or utilization, on actionable rows only.
func wlShownIf(value, usage, request, rec, selector, by string) string {
	return fmt.Sprintf(`(%s) and on (%s) (%s)`, value, by, wlSignal(usage, request, rec, selector, by))
}

// unsetLimitQuery returns the limit, or +Inf when a request exists and no limit is set.
// +Inf is mapped to "No limit" so an empty stat does not read as a failed query.
// A recorded request of zero is still a sample, and 0 * +Inf is NaN, so a present
// request is lifted above zero before the multiplication. An absent request stays absent.
func unsetLimitQuery(limitMetric, requestMetric, selector, by string) string {
	limit := fmt.Sprintf(`max by (%s) (max_over_time(%s{%s}[$days]))`, by, limitMetric, selector)
	request := fmt.Sprintf(`max by (%s) (max_over_time(%s{%s}[$days]))`, by, requestMetric, selector)
	return fmt.Sprintf(`(%s) or (clamp_min(%s, 1) * +Inf)`, limit, request)
}

// noLimitMappings rewrites +Inf on a limit stat to the text "No limit".
func noLimitMappings() []any {
	return []any{
		map[string]any{
			"kind": "Value",
			"spec": map[string]any{
				"value": "Infinity",
				"result": map[string]any{
					"value": "No limit",
					"color": "#8a8a8a",
				},
			},
		},
	}
}

// WorkloadCPURecommendationPanel renders the overview CPU recommendation stat.
func WorkloadCPURecommendationPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Recommendation",
		Description: "CPU recommendation across all workloads in the selected cluster",
		Query:       wlStatWindow("acm_rs:workload:cpu_recommendation", cpuSelector),
		Unit:        &dashboards.DecimalUnit,
		Decimals:    2,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadCPUUsagePanel renders the overview CPU usage stat.
func WorkloadCPUUsagePanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Usage",
		Description: "CPU usage across all workloads in the selected cluster",
		Query:       wlStatWindow("acm_rs:workload:cpu_usage", cpuSelector),
		Unit:        &dashboards.DecimalUnit,
		Decimals:    2,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadCPURequestPanel renders the overview CPU request stat.
func WorkloadCPURequestPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Request",
		Description: "CPU request across all workloads in the selected cluster",
		Query:       wlStatWindow("acm_rs:workload:cpu_request", cpuSelector),
		Unit:        &dashboards.DecimalUnit,
		Decimals:    2,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadCPULimitPanel renders the overview CPU limit stat.
func WorkloadCPULimitPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Limit",
		Description: "CPU limit across all workloads in the selected cluster",
		Query:       wlStatWindow("acm_rs:workload:cpu_limit", cpuSelector),
		Unit:        &dashboards.DecimalUnit,
		Decimals:    2,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadCPUUtilizationPanel renders the overview CPU utilization (usage/request) stat.
func WorkloadCPUUtilizationPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Utilization",
		Description: "CPU utilization percentage across all workloads (usage / request)",
		Query:       wlStatUtil("acm_rs:workload:cpu_usage", "acm_rs:workload:cpu_request", cpuSelector),
		Unit:        &dashboards.PercentDecimalUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  nsUtilizationThreshold,
	})
}

// WorkloadMemRecommendationPanel renders the overview memory recommendation stat.
func WorkloadMemRecommendationPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Recommendation",
		Description: "Memory recommendation across all workloads in the selected cluster",
		Query:       wlStatWindow("acm_rs:workload:memory_recommendation", memSelector),
		Unit:        &dashboards.BytesUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadMemUsagePanel renders the overview memory usage stat.
func WorkloadMemUsagePanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Usage",
		Description: "Memory usage across all workloads in the selected cluster",
		Query:       wlStatWindow("acm_rs:workload:memory_usage", memSelector),
		Unit:        &dashboards.BytesUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadMemRequestPanel renders the overview memory request stat.
func WorkloadMemRequestPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Request",
		Description: "Memory request across all workloads in the selected cluster",
		Query:       wlStatWindow("acm_rs:workload:memory_request", memSelector),
		Unit:        &dashboards.BytesUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadMemLimitPanel renders the overview memory limit stat.
func WorkloadMemLimitPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Limit",
		Description: "Memory limit across all workloads in the selected cluster",
		Query:       wlStatWindow("acm_rs:workload:memory_limit", memSelector),
		Unit:        &dashboards.BytesUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadMemUtilizationPanel renders the overview memory utilization (usage/request) stat.
func WorkloadMemUtilizationPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Utilization",
		Description: "Memory utilization percentage across all workloads (usage / request)",
		Query:       wlStatUtil("acm_rs:workload:memory_usage", "acm_rs:workload:memory_request", memSelector),
		Unit:        &dashboards.PercentDecimalUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  nsUtilizationThreshold,
	})
}

// timeSeriesPercentChart returns shared chart options for percent-unit time
// series panels (e.g. top-workloads CPU/Memory utilization).
func timeSeriesPercentChart() panel.Option {
	return timeSeriesPanel.Chart(
		timeSeriesPanel.WithYAxis(timeSeriesPanel.YAxis{
			Format: &commonSdk.Format{Unit: &dashboards.PercentDecimalUnit, DecimalPlaces: 2},
		}),
		timeSeriesPanel.WithLegend(timeSeriesPanel.Legend{
			Position: timeSeriesPanel.BottomPosition,
			Mode:     timeSeriesPanel.ListMode,
		}),
		timeSeriesPanel.WithVisual(timeSeriesPanel.Visual{
			Display:      timeSeriesPanel.LineDisplay,
			ConnectNulls: true,
			LineWidth:    1.25,
			AreaOpacity:  0.4,
			PointRadius:  2.75,
		}),
	)
}

// WorkloadCPUTopWorkloadsPanel renders the top-20 workloads by CPU utilization.
func WorkloadCPUTopWorkloadsPanel(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("CPU Usage to Request Ratio of Top Workloads",
		panel.Description("CPU utilization of the top 20 workloads by usage/request ratio"),
		timeSeriesPercentChart(),
		panel.AddQuery(
			query.PromQL(
				`topk(20, sum by (namespace, workload, workload_type) (acm_rs:workload:cpu_usage{cluster="$cluster", profile="$cpu_profile", namespace=~"$namespace"}) / sum by (namespace, workload, workload_type) (acm_rs:workload:cpu_request{cluster="$cluster", profile="$cpu_profile", namespace=~"$namespace"}))`,
				dashboards.AddQueryDataSource(datasourceName),
				query.SeriesNameFormat("{{namespace}}/{{workload}} ({{workload_type}})"),
			),
		),
	)
}

// WorkloadMemTopWorkloadsPanel renders the top-20 workloads by memory utilization.
func WorkloadMemTopWorkloadsPanel(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Memory Usage to Request Ratio of Top Workloads",
		panel.Description("Memory utilization of the top 20 workloads by usage/request ratio"),
		timeSeriesPercentChart(),
		panel.AddQuery(
			query.PromQL(
				`topk(20, sum by (namespace, workload, workload_type) (acm_rs:workload:memory_usage{cluster="$cluster", profile="$memory_profile", namespace=~"$namespace"}) / sum by (namespace, workload, workload_type) (acm_rs:workload:memory_request{cluster="$cluster", profile="$memory_profile", namespace=~"$namespace"}))`,
				dashboards.AddQueryDataSource(datasourceName),
				query.SeriesNameFormat("{{namespace}}/{{workload}} ({{workload_type}})"),
			),
		),
	)
}

// resourceTable builds a full table panel for workload or pod right-sizing,
// with columns for recommendation, usage, request, limit, utilization, and a
// drill-down link to the detail dashboard. When includePod is true, the table
// uses pod-level grouping and links to the pod detail dashboard.
func resourceTable(title, description, datasourceName, selector, usage, request, limit, rec string, cpu bool, project string, includePod bool) panelgroup.Option {
	detailLink := workloadDataLink(project, "Workload Detailed View")
	if includePod {
		detailLink = podDataLink(project, "Pod Detailed View")
	}
	by := "namespace, workload, workload_type"
	joinCols := []string{"namespace", "workload", "workload_type"}
	cellSettings := []tablePanel.CellSettings{
		{Condition: tablePanel.Condition{Kind: tablePanel.MiscConditionKind, Spec: &tablePanel.MiscConditionSpec{Value: tablePanel.NullValue}}, Text: "N/A"},
	}
	usageUnit := &dashboards.DecimalUnit
	valueDecimals := 2
	if cpu {
		valueDecimals = cpuCoreDecimals
	} else {
		usageUnit = &dashboards.BytesUnit
	}
	cols := []ColumnSettingsWithLink{
		{Name: "timestamp", Hide: true},
		{Name: "namespace", Header: "Namespace", Align: tablePanel.LeftAlign, EnableSorting: true, DataLink: detailLink},
		{Name: "workload", Header: "Workload", Align: tablePanel.LeftAlign, EnableSorting: true, DataLink: detailLink},
		nsTblCol("workload_type", "Type", tablePanel.LeftAlign, nil),
	}
	if includePod {
		// Leave an unset limit blank. A missing value is not a zero request.
		cellSettings = nil
		by = "namespace, pod, workload, workload_type"
		joinCols = []string{"namespace", "pod", "workload", "workload_type"}
		cols = []ColumnSettingsWithLink{
			{Name: "timestamp", Hide: true},
			{Name: "namespace", Header: "Namespace", Align: tablePanel.LeftAlign, EnableSorting: true, DataLink: detailLink},
			{Name: "pod", Header: "Pod", Align: tablePanel.LeftAlign, EnableSorting: true, DataLink: detailLink},
			{Name: "workload", Header: "Workload", Align: tablePanel.LeftAlign, EnableSorting: true, DataLink: detailLink},
			nsTblCol("workload_type", "Type", tablePanel.LeftAlign, nil),
		}
	}
	utilHeader, usageHeader, reqHeader, limHeader, recHeader := "CPU Utilization %", "CPU Usage", "CPU Request", "CPU Limit", "CPU Recommendation"
	if !cpu {
		utilHeader, usageHeader, reqHeader, limHeader, recHeader = "Memory Utilization %", "Memory Usage", "Memory Request", "Memory Limit", "Memory Recommendation"
	}
	cols = append(cols,
		nsTblCol("value #1", utilHeader, tablePanel.RightAlign,
			&commonSdk.Format{Unit: &dashboards.PercentDecimalUnit, DecimalPlaces: 2},
			func(c *ColumnSettingsWithLink) { c.Sort = tablePanel.DescSort }),
		nsTblCol("value #2", usageHeader, tablePanel.RightAlign,
			&commonSdk.Format{Unit: usageUnit, DecimalPlaces: valueDecimals}),
		nsTblCol("value #3", reqHeader, tablePanel.RightAlign,
			&commonSdk.Format{Unit: usageUnit, DecimalPlaces: valueDecimals}),
		nsTblCol("value #4", limHeader, tablePanel.RightAlign,
			&commonSdk.Format{Unit: usageUnit, DecimalPlaces: valueDecimals}),
		nsTblCol("value #5", recHeader, tablePanel.RightAlign,
			&commonSdk.Format{Unit: usageUnit, DecimalPlaces: valueDecimals}),
	)
	options := []panel.Option{
		panel.Description(description),
		TableWithLinks(TablePluginSpec{
			ColumnSettings: cols,
			CellSettings:   cellSettings,
			Transforms: []commonSdk.Transform{
				{Kind: commonSdk.MergeSeriesKind, Spec: commonSdk.MergeSeriesSpec{}},
				{Kind: commonSdk.JoinByColumValueKind, Spec: commonSdk.JoinByColumnValueSpec{Columns: joinCols}},
			},
			EnableFiltering: true,
		}),
		panel.AddQuery(query.PromQL(wlShownIf(wlTableUtil(usage, request, selector, by), usage, request, rec, selector, by), dashboards.AddQueryDataSource(datasourceName))),
		panel.AddQuery(query.PromQL(wlShown(usage, usage, request, rec, selector, by), dashboards.AddQueryDataSource(datasourceName))),
		panel.AddQuery(query.PromQL(wlShown(request, usage, request, rec, selector, by), dashboards.AddQueryDataSource(datasourceName))),
		panel.AddQuery(query.PromQL(wlShownIf(wlTable(limit, selector, by), usage, request, rec, selector, by), dashboards.AddQueryDataSource(datasourceName))),
		panel.AddQuery(query.PromQL(wlShown(rec, usage, request, rec, selector, by), dashboards.AddQueryDataSource(datasourceName))),
	}
	return panelgroup.AddPanel(title, options...)
}

// WorkloadCPUTablePanel renders the workload overview CPU right-sizing table.
func WorkloadCPUTablePanel(datasourceName string, project string) panelgroup.Option {
	return resourceTable("Workload CPU Table",
		"CPU utilization, usage, request, limit, and recommendation per workload.\nA row is listed when usage, request, or recommendation is above zero.\nClick Workload or Namespace to see detailed view.",
		datasourceName, cpuSelector,
		"acm_rs:workload:cpu_usage", "acm_rs:workload:cpu_request", "acm_rs:workload:cpu_limit", "acm_rs:workload:cpu_recommendation",
		true, project, false)
}

// WorkloadMemTablePanel renders the workload overview memory right-sizing table.
func WorkloadMemTablePanel(datasourceName string, project string) panelgroup.Option {
	return resourceTable("Workload Memory Table",
		"Memory utilization, usage, request, limit, and recommendation per workload.\nA row is listed when usage, request, or recommendation is above zero.\nClick Workload or Namespace to see detailed view.",
		datasourceName, memSelector,
		"acm_rs:workload:memory_usage", "acm_rs:workload:memory_request", "acm_rs:workload:memory_limit", "acm_rs:workload:memory_recommendation",
		false, project, false)
}

// PodCPUTablePanel renders the pod overview CPU right-sizing table.
func PodCPUTablePanel(datasourceName string, project string) panelgroup.Option {
	return resourceTable("Pod CPU Table",
		"CPU utilization, usage, request, limit, and recommendation per pod.\nA row is listed when usage, request, or recommendation is above zero.",
		datasourceName, cpuSelector,
		"acm_rs:pod:cpu_usage", "acm_rs:pod:cpu_request", "acm_rs:pod:cpu_limit", "acm_rs:pod:cpu_recommendation",
		true, project, true)
}

// PodMemTablePanel renders the pod overview memory right-sizing table.
func PodMemTablePanel(datasourceName string, project string) panelgroup.Option {
	return resourceTable("Pod Memory Table",
		"Memory utilization, usage, request, limit, and recommendation per pod.\nA row is listed when usage, request, or recommendation is above zero.",
		datasourceName, memSelector,
		"acm_rs:pod:memory_usage", "acm_rs:pod:memory_request", "acm_rs:pod:memory_limit", "acm_rs:pod:memory_recommendation",
		false, project, true)
}

const (
	podCPUDetail = `cluster="$cluster", profile="$cpu_profile", namespace="$namespace", pod="$pod"`
	podMemDetail = `cluster="$cluster", profile="$memory_profile", namespace="$namespace", pod="$pod"`
)

// podDetailStat builds a stat panel for the pod detail dashboard showing the
// max_over_time value of a single metric over the selected $days window.
func podDetailStat(datasource, title, description, metric, selector string, unit *string, decimals int, thresholds *commonSdk.Thresholds) panelgroup.Option {
	return BuildStatPanel(datasource, StatPanelConfig{
		Title: title, Description: description,
		Query: `max by (cluster, profile, namespace, pod, workload, workload_type)(max_over_time(` + metric + `{` + selector + `}[$days]))`,
		Unit:  unit, Decimals: decimals, FontSize: 40, Thresholds: thresholds,
	})
}

// limitDetailStat renders a limit stat. An unset limit with a request shows "No limit".
func limitDetailStat(datasource, title, description, limitMetric, requestMetric, selector, by string, unit *string, decimals int, thresholds *commonSdk.Thresholds) panelgroup.Option {
	return BuildStatPanel(datasource, StatPanelConfig{
		Title: title, Description: description,
		Query:      unsetLimitQuery(limitMetric, requestMetric, selector, by),
		Unit:       unit,
		Decimals:   decimals,
		FontSize:   40,
		Thresholds: thresholds,
		Mappings:   noLimitMappings(),
	})
}

// podDetailRatioStat builds a stat panel showing the utilization ratio
// (usage / request) for the pod detail dashboard.
func podDetailRatioStat(datasource, title, description, usage, request, selector string, unit *string, thresholds *commonSdk.Thresholds) panelgroup.Option {
	return BuildStatPanel(datasource, StatPanelConfig{
		Title: title, Description: description,
		Query: `max by (cluster, profile, namespace, pod, workload, workload_type)(max_over_time(` + usage + `{` + selector + `}[$days]) / max_over_time(` + request + `{` + selector + `}[$days]))`,
		Unit:  unit, Decimals: 1, FontSize: 40, Thresholds: thresholds,
	})
}

// PodDetailCPURecommendationStatPanel renders the pod-detail CPU recommendation stat.
func PodDetailCPURecommendationStatPanel(datasource string) panelgroup.Option {
	return podDetailStat(datasource, "CPU Recommendation", "Recommended CPU cores for the selected pod based on usage profile.", "acm_rs:pod:cpu_recommendation", podCPUDetail, &dashboards.DecimalUnit, cpuCoreDecimals, nsStatThreshold)
}

// PodDetailCPUUsageStatPanel renders the pod-detail CPU usage stat.
func PodDetailCPUUsageStatPanel(datasource string) panelgroup.Option {
	return podDetailStat(datasource, "CPU Usage", "Actual CPU cores consumed by the selected pod over the aggregation period.", "acm_rs:pod:cpu_usage", podCPUDetail, &dashboards.DecimalUnit, cpuCoreDecimals, detailGrayThreshold)
}

// PodDetailCPURequestStatPanel renders the pod-detail CPU request stat.
func PodDetailCPURequestStatPanel(datasource string) panelgroup.Option {
	return podDetailStat(datasource, "CPU Request", "CPU cores requested by the selected pod.", "acm_rs:pod:cpu_request", podCPUDetail, &dashboards.DecimalUnit, cpuCoreDecimals, detailGrayThreshold)
}

// PodDetailCPULimitStatPanel renders the pod-detail CPU limit stat.
func PodDetailCPULimitStatPanel(datasource string) panelgroup.Option {
	return limitDetailStat(datasource, "CPU Limit", "CPU cores limit for the selected pod. Shows No limit when a request exists and no limit is set.", "acm_rs:pod:cpu_limit", "acm_rs:pod:cpu_request", podCPUDetail, podStatBy, &dashboards.DecimalUnit, cpuCoreDecimals, detailGrayThreshold)
}

// PodDetailCPUUtilizationStatPanel renders the pod-detail CPU utilization stat.
func PodDetailCPUUtilizationStatPanel(datasource string) panelgroup.Option {
	return podDetailRatioStat(datasource, "CPU Utilization", "CPU usage divided by CPU request for the selected pod.", "acm_rs:pod:cpu_usage", "acm_rs:pod:cpu_request", podCPUDetail, &dashboards.PercentDecimalUnit, detailPercentThreshold)
}

// PodDetailMemRecommendationStatPanel renders the pod-detail memory recommendation stat.
func PodDetailMemRecommendationStatPanel(datasource string) panelgroup.Option {
	return podDetailStat(datasource, "Memory Recommendation", "Recommended memory for the selected pod based on usage profile.", "acm_rs:pod:memory_recommendation", podMemDetail, &dashboards.BytesUnit, 1, nsStatThreshold)
}

// PodDetailMemUsageStatPanel renders the pod-detail memory usage stat.
func PodDetailMemUsageStatPanel(datasource string) panelgroup.Option {
	return podDetailStat(datasource, "Memory Usage", "Actual memory consumed by the selected pod over the aggregation period.", "acm_rs:pod:memory_usage", podMemDetail, &dashboards.BytesUnit, 1, detailGrayThreshold)
}

// PodDetailMemRequestStatPanel renders the pod-detail memory request stat.
func PodDetailMemRequestStatPanel(datasource string) panelgroup.Option {
	return podDetailStat(datasource, "Memory Request", "Memory requested by the selected pod.", "acm_rs:pod:memory_request", podMemDetail, &dashboards.BytesUnit, 1, detailGrayThreshold)
}

// PodDetailMemLimitStatPanel renders the pod-detail memory limit stat.
func PodDetailMemLimitStatPanel(datasource string) panelgroup.Option {
	return limitDetailStat(datasource, "Memory Limit", "Memory limit for the selected pod. Shows No limit when a request exists and no limit is set.", "acm_rs:pod:memory_limit", "acm_rs:pod:memory_request", podMemDetail, podStatBy, &dashboards.BytesUnit, 1, detailGrayThreshold)
}

// PodDetailMemUtilizationStatPanel renders the pod-detail memory utilization stat.
func PodDetailMemUtilizationStatPanel(datasource string) panelgroup.Option {
	return podDetailRatioStat(datasource, "Memory Utilization", "Memory usage divided by memory request for the selected pod.", "acm_rs:pod:memory_usage", "acm_rs:pod:memory_request", podMemDetail, &dashboards.PercentDecimalUnit, detailPercentThreshold)
}

// PodDetailCPUTimeSeriesPanel renders the pod-detail CPU usage/request/limit/recommendation chart.
func PodDetailCPUTimeSeriesPanel(datasource string) panelgroup.Option {
	return detailTimeSeries("CPU Over Time - Pod", "CPU usage, request, limit, and recommendation for the selected pod.", datasource, &dashboards.DecimalUnit, cpuCoreDecimals,
		"acm_rs:pod:cpu_usage", "acm_rs:pod:cpu_request", "acm_rs:pod:cpu_limit", "acm_rs:pod:cpu_recommendation", podCPUDetail)
}

// PodDetailMemTimeSeriesPanel renders the pod-detail memory usage/request/limit/recommendation chart.
func PodDetailMemTimeSeriesPanel(datasource string) panelgroup.Option {
	return detailTimeSeries("Memory Over Time - Pod", "Memory usage, request, limit, and recommendation for the selected pod.", datasource, &dashboards.BytesUnit, 2,
		"acm_rs:pod:memory_usage", "acm_rs:pod:memory_request", "acm_rs:pod:memory_limit", "acm_rs:pod:memory_recommendation", podMemDetail)
}

// WorkloadDetailCPURecommendationStatPanel renders the workload-detail CPU recommendation stat.
func WorkloadDetailCPURecommendationStatPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Recommendation",
		Description: "Recommended CPU cores for the selected workload based on usage profile.",
		Query:       `max by (cluster, profile, namespace, workload, workload_type)(max_over_time(acm_rs:workload:cpu_recommendation{` + wlCPUDetail + `}[$days]))`,
		Unit:        &dashboards.DecimalUnit,
		Decimals:    cpuCoreDecimals,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadDetailCPUUsageStatPanel renders the workload-detail CPU usage stat.
func WorkloadDetailCPUUsageStatPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Usage",
		Description: "Actual CPU cores consumed by the selected workload over the aggregation period.",
		Query:       `max by (cluster, profile, namespace, workload, workload_type)(max_over_time(acm_rs:workload:cpu_usage{` + wlCPUDetail + `}[$days]))`,
		Unit:        &dashboards.DecimalUnit,
		Decimals:    cpuCoreDecimals,
		FontSize:    40,
		Thresholds:  detailGrayThreshold,
	})
}

// WorkloadDetailCPURequestStatPanel renders the workload-detail CPU request stat.
func WorkloadDetailCPURequestStatPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Request",
		Description: "CPU cores requested (allocated) for the selected workload.",
		Query:       `max by (cluster, profile, namespace, workload, workload_type)(max_over_time(acm_rs:workload:cpu_request{` + wlCPUDetail + `}[$days]))`,
		Unit:        &dashboards.DecimalUnit,
		Decimals:    cpuCoreDecimals,
		FontSize:    40,
		Thresholds:  detailGrayThreshold,
	})
}

// WorkloadDetailCPULimitStatPanel renders the workload-detail CPU limit stat.
func WorkloadDetailCPULimitStatPanel(datasourceName string) panelgroup.Option {
	return limitDetailStat(datasourceName, "CPU Limit", "CPU cores limit for the selected workload. Shows No limit when a request exists and no limit is set.", "acm_rs:workload:cpu_limit", "acm_rs:workload:cpu_request", wlCPUDetail, wlStatBy, &dashboards.DecimalUnit, cpuCoreDecimals, detailGrayThreshold)
}

// WorkloadDetailCPUUtilizationStatPanel renders the workload-detail CPU utilization stat.
func WorkloadDetailCPUUtilizationStatPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "CPU Utilization",
		Description: "CPU utilization ratio for the selected workload.\nCalculated as CPU Usage / CPU Request.",
		Query:       `max by (cluster, profile, namespace, workload, workload_type)(max_over_time(acm_rs:workload:cpu_usage{` + wlCPUDetail + `}[$days]) / max_over_time(acm_rs:workload:cpu_request{` + wlCPUDetail + `}[$days]))`,
		Unit:        &dashboards.PercentDecimalUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  detailPercentThreshold,
	})
}

// detailTimeSeries builds a time-series panel for the workload or pod detail
// dashboard, overlaying usage, request, limit, and recommendation lines.
func detailTimeSeries(title, description, datasourceName string, unit *string, decimals int, usage, request, limit, rec, selector string) panelgroup.Option {
	return panelgroup.AddPanel(title,
		panel.Description(description),
		timeSeriesPanel.Chart(
			timeSeriesPanel.WithYAxis(timeSeriesPanel.YAxis{
				Format: &commonSdk.Format{Unit: unit, DecimalPlaces: decimals},
			}),
			timeSeriesPanel.WithLegend(timeSeriesPanel.Legend{
				Position: timeSeriesPanel.BottomPosition,
				Mode:     timeSeriesPanel.ListMode,
			}),
			timeSeriesPanel.WithVisual(timeSeriesPanel.Visual{
				Display:      timeSeriesPanel.LineDisplay,
				ConnectNulls: true,
				LineWidth:    1.25,
				AreaOpacity:  0.4,
				PointRadius:  2.75,
			}),
		),
		panel.AddQuery(query.PromQL(usage+`{`+selector+`}`, dashboards.AddQueryDataSource(datasourceName), query.SeriesNameFormat("Usage"))),
		panel.AddQuery(query.PromQL(request+`{`+selector+`}`, dashboards.AddQueryDataSource(datasourceName), query.SeriesNameFormat("Request"))),
		panel.AddQuery(query.PromQL(limit+`{`+selector+`}`, dashboards.AddQueryDataSource(datasourceName), query.SeriesNameFormat("Limit"))),
		panel.AddQuery(query.PromQL(rec+`{`+selector+`}`, dashboards.AddQueryDataSource(datasourceName), query.SeriesNameFormat("Recommendation"))),
	)
}

// WorkloadDetailCPUTimeSeriesPanel renders the workload-detail CPU time-series chart.
func WorkloadDetailCPUTimeSeriesPanel(datasourceName string) panelgroup.Option {
	return detailTimeSeries("CPU Over Time - Workload",
		"CPU usage, request, limit, and recommendation over time for the selected workload.",
		datasourceName, &dashboards.DecimalUnit, cpuCoreDecimals,
		"acm_rs:workload:cpu_usage", "acm_rs:workload:cpu_request", "acm_rs:workload:cpu_limit", "acm_rs:workload:cpu_recommendation",
		wlCPUDetail)
}

// WorkloadDetailMemRecommendationStatPanel renders the workload-detail memory recommendation stat.
func WorkloadDetailMemRecommendationStatPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Recommendation",
		Description: "Recommended memory for the selected workload based on usage profile.",
		Query:       `max by (cluster, profile, namespace, workload, workload_type)(max_over_time(acm_rs:workload:memory_recommendation{` + wlMemDetail + `}[$days]))`,
		Unit:        &dashboards.BytesUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  nsStatThreshold,
	})
}

// WorkloadDetailMemUsageStatPanel renders the workload-detail memory usage stat.
func WorkloadDetailMemUsageStatPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Usage",
		Description: "Actual memory consumed by the selected workload over the aggregation period.",
		Query:       `max by (cluster, profile, namespace, workload, workload_type)(max_over_time(acm_rs:workload:memory_usage{` + wlMemDetail + `}[$days]))`,
		Unit:        &dashboards.BytesUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  detailGrayThreshold,
	})
}

// WorkloadDetailMemRequestStatPanel renders the workload-detail memory request stat.
func WorkloadDetailMemRequestStatPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Request",
		Description: "Memory requested (allocated) for the selected workload.",
		Query:       `max by (cluster, profile, namespace, workload, workload_type)(max_over_time(acm_rs:workload:memory_request{` + wlMemDetail + `}[$days]))`,
		Unit:        &dashboards.BytesUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  detailGrayThreshold,
	})
}

// WorkloadDetailMemLimitStatPanel renders the workload-detail memory limit stat.
func WorkloadDetailMemLimitStatPanel(datasourceName string) panelgroup.Option {
	return limitDetailStat(datasourceName, "Memory Limit", "Memory limit for the selected workload. Shows No limit when a request exists and no limit is set.", "acm_rs:workload:memory_limit", "acm_rs:workload:memory_request", wlMemDetail, wlStatBy, &dashboards.BytesUnit, 1, detailGrayThreshold)
}

// WorkloadDetailMemUtilizationStatPanel renders the workload-detail memory utilization stat.
func WorkloadDetailMemUtilizationStatPanel(datasourceName string) panelgroup.Option {
	return BuildStatPanel(datasourceName, StatPanelConfig{
		Title:       "Memory Utilization",
		Description: "Memory utilization ratio for the selected workload.\nCalculated as Memory Usage / Memory Request.",
		Query:       `max by (cluster, profile, namespace, workload, workload_type)(max_over_time(acm_rs:workload:memory_usage{` + wlMemDetail + `}[$days]) / max_over_time(acm_rs:workload:memory_request{` + wlMemDetail + `}[$days]))`,
		Unit:        &dashboards.PercentDecimalUnit,
		Decimals:    1,
		FontSize:    40,
		Thresholds:  detailPercentThreshold,
	})
}

// WorkloadDetailMemTimeSeriesPanel renders the workload-detail memory time-series chart.
func WorkloadDetailMemTimeSeriesPanel(datasourceName string) panelgroup.Option {
	return detailTimeSeries("Memory Over Time - Workload",
		"Memory usage, request, limit, and recommendation over time for the selected workload.",
		datasourceName, &dashboards.BytesUnit, 2,
		"acm_rs:workload:memory_usage", "acm_rs:workload:memory_request", "acm_rs:workload:memory_limit", "acm_rs:workload:memory_recommendation",
		wlMemDetail)
}

// WorkloadDetailPodCPUTablePanel renders the per-pod CPU table on the workload detail dashboard.
func WorkloadDetailPodCPUTablePanel(datasourceName string, project string) panelgroup.Option {
	return resourceTable("Pod CPU Table",
		"CPU usage, request, limit, and recommendation for pods in the selected workload.",
		datasourceName, wlCPUDetail,
		"acm_rs:pod:cpu_usage", "acm_rs:pod:cpu_request", "acm_rs:pod:cpu_limit", "acm_rs:pod:cpu_recommendation",
		true, project, true)
}

// WorkloadDetailPodMemTablePanel renders the per-pod memory table on the workload detail dashboard.
func WorkloadDetailPodMemTablePanel(datasourceName string, project string) panelgroup.Option {
	return resourceTable("Pod Memory Table",
		"Memory usage, request, limit, and recommendation for pods in the selected workload.",
		datasourceName, wlMemDetail,
		"acm_rs:pod:memory_usage", "acm_rs:pod:memory_request", "acm_rs:pod:memory_limit", "acm_rs:pod:memory_recommendation",
		false, project, true)
}

// WorkloadBackToMainDashboardPanel renders a markdown link panel for navigating
// from the workload detail dashboard back to the workload overview.
func WorkloadBackToMainDashboardPanel(_ string, project string) panelgroup.Option {
	backURL := fmt.Sprintf(
		"/monitoring/v2/dashboards/view?dashboard=acm-rs-workload-overview&project=%s"+
			"&var-cluster=$cluster&var-namespace=$namespace&var-days=$days"+
			"&var-cpu_profile=$cpu_profile&var-memory_profile=$memory_profile&start=$__range",
		project,
	)
	return panelgroup.AddPanel("Back to Main Dashboard",
		panel.Description("Back to Main Dashboard"),
		markdownPanel.Markdown(fmt.Sprintf("[Back to Main Dashboard](%s)", backURL)),
		panel.AddLink(backURL,
			link.Name("Back to Main Dashboard"),
			link.Tooltip("Back to Main Dashboard"),
		),
	)
}

// PodBackToMainDashboardPanel renders a markdown link panel for navigating
// from the pod detail dashboard back to the pod overview.
func PodBackToMainDashboardPanel(_ string, project string) panelgroup.Option {
	backURL := fmt.Sprintf("/monitoring/v2/dashboards/view?dashboard=acm-rs-pod-overview&project=%s&var-cluster=$cluster&var-namespace=$namespace&var-days=$days&var-cpu_profile=$cpu_profile&var-memory_profile=$memory_profile&start=$__range", project)
	return panelgroup.AddPanel("Back to Pod Dashboard", panel.Description("Back to Pod Dashboard"), markdownPanel.Markdown(fmt.Sprintf("[Back to Pod Dashboard](%s)", backURL)), panel.AddLink(backURL, link.Name("Back to Pod Dashboard"), link.Tooltip("Back to Pod Dashboard")))
}
