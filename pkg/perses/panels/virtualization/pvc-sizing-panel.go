package virtualization

import (
	"fmt"

	"github.com/perses/community-mixins/pkg/dashboards"
	commonSdk "github.com/perses/perses/go-sdk/common"
	"github.com/perses/perses/go-sdk/panel"
	panelgroup "github.com/perses/perses/go-sdk/panel-group"
	"github.com/perses/plugins/prometheus/sdk/go/query"
	statPanel "github.com/perses/plugins/statchart/sdk/go"
	tablePanel "github.com/perses/plugins/table/sdk/go"
)

func PVCSizingPanels(datasource string) []panelgroup.Option {
	addQuery := func(expr string) panel.Option {
		return panel.AddQuery(query.PromQL(expr, dashboards.AddQueryDataSource(datasource)))
	}
	stat := func(title, expr, unit string) panelgroup.Option {
		return panelgroup.AddPanel(title,
			panel.Description("All selected CDI-sized PVCs with a measured capacity, original request, overhead and PVC spec at the end of the time range."),
			statPanel.Chart(statPanel.Calculation("last-number"), statPanel.Format(commonSdk.Format{Unit: &unit})),
			addQuery(expr))
	}
	bytes := &commonSdk.Format{Unit: &dashboards.BytesUnit}
	percent := &commonSdk.Format{Unit: &dashboards.PercentUnit}
	columns := []tablePanel.ColumnSettings{
		{Name: "timestamp", Hide: true},
		{Name: "cluster", Header: "Cluster", EnableSorting: true},
		{Name: "namespace", Header: "Namespace", EnableSorting: true},
		{Name: "persistentvolumeclaim", Header: "PVC", EnableSorting: true},
		{Name: "uid", Header: "PVC UID"},
		{Name: "storageclass", Header: "Storage Class", EnableSorting: true},
		{Name: "provisioner", Header: "Provisioner"},
		{Name: "minsupportedsizecomparison", Header: "Profile Minimum vs. CDI Recommendation"},
		{Name: "name", Header: "VM (if unique)"},
	}
	opts := []panel.Option{panel.Description("Only claims with capacity above their original request. The current profile minimum can be below, equal to, or above CDI's recommendation. 'none' means no valid positive minimum is configured; 'no_recommendation' means CDI has no recommendation for the configured minimum. A blank comparison means data is unavailable. The profile may have changed since provisioning, and the current PVC spec may include a later expansion.")}
	for i, field := range []struct {
		title, expr string
		format      *commonSdk.Format
	}{
		{"Originally Requested", pvcOriginal + pvcRows, bytes},
		{"Allocated", pvcAllocated + pvcRows, bytes},
		{"Extra", pvcDetails, bytes},
		{"Extra / Requested", pvcPercent + pvcRows, percent},
		{"Filesystem Overhead", pvcOverhead + pvcRows, bytes},
		{"PVC Spec", pvcSpec + pvcRows, bytes},
		{"Minimum or Later Expansion", pvcMinOrResize + pvcRows, bytes},
		{"Capacity Above Spec", pvcVendor + pvcRows, bytes},
	} {
		columns = append(columns, tablePanel.ColumnSettings{Name: fmt.Sprintf("value #%d", i+1), Header: field.title, EnableSorting: true, Format: field.format})
		opts = append(opts, addQuery(field.expr))
	}
	opts = append(opts, tablePanel.Table(tablePanel.WithColumnSettings(columns), tablePanel.Transform([]commonSdk.Transform{
		{Kind: commonSdk.MergeSeriesKind, Spec: commonSdk.MergeSeriesSpec{}},
		{Kind: commonSdk.JoinByColumValueKind, Spec: commonSdk.JoinByColumnValueSpec{Columns: []string{"cluster", "namespace", "persistentvolumeclaim", "uid", "storageclass"}}},
	})))
	return []panelgroup.Option{
		stat("Extra Capacity", pvcSumExtra, dashboards.BytesUnit), stat("Extra / Requested", pvcSumPercent, dashboards.PercentUnit),
		stat("Total Allocated", pvcSumAllocated, dashboards.BytesUnit), stat("Total Originally Requested", pvcSumRequested, dashboards.BytesUnit),
		panelgroup.AddPanel("PVCs Allocated Above Request", opts...),
		panelgroup.AddPanel("Extra Capacity by Storage Class and Provisioner", tablePanel.Table(tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
			{Name: "timestamp", Hide: true},
			{Name: "cluster", Header: "Cluster"},
			{Name: "storageclass", Header: "Storage Class"},
			{Name: "provisioner", Header: "Provisioner"},
			{Name: "minsupportedsizecomparison", Header: "Profile Minimum vs. CDI Recommendation"},
			{Name: "value", Header: "Extra Capacity", Format: bytes, EnableSorting: true},
		})), addQuery(pvcClassSummary)),
		panelgroup.AddPanel("VMs Referencing Inflated PVCs", panel.Description("One row per reported VM/PVC association. Shared PVCs count only once in totals; unattached PVCs remain in the sizing table."),
			tablePanel.Table(tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				{Name: "timestamp", Hide: true},
				{Name: "value", Hide: true},
				{Name: "cluster", Header: "Cluster"},
				{Name: "namespace", Header: "Namespace"},
				{Name: "persistentvolumeclaim", Header: "PVC"},
				{Name: "name", Header: "VM Name"},
			})), addQuery(pvcVMs)),
	}
}
