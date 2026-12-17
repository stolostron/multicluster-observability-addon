package acm

import (
	"github.com/perses/community-mixins/pkg/dashboards"
	commonSdk "github.com/perses/perses/go-sdk/common"
	"github.com/perses/perses/go-sdk/panel"
	panelgroup "github.com/perses/perses/go-sdk/panel-group"
	markdownPanel "github.com/perses/plugins/markdown/sdk/go"
	"github.com/perses/plugins/prometheus/sdk/go/query"
	statPanel "github.com/perses/plugins/statchart/sdk/go"
	tablePanel "github.com/perses/plugins/table/sdk/go"
	timeSeriesPanel "github.com/perses/plugins/timeserieschart/sdk/go"
)

var daysUnit = string(commonSdk.DaysUnit)

func addBucketQuery(datasourceName, key string, opts ...query.Option) panel.Option {
	return addCardinalityQuery(datasourceName, ThanosBucketQueries[key], opts...)
}

func bucketStatOptions(unit string) panel.Option {
	return statPanel.Chart(
		statPanel.Calculation("last-number"),
		statPanel.Format(commonSdk.Format{Unit: &unit}),
		statPanel.WithSparkline(statPanel.Sparkline{}),
	)
}

var lastMaxLegend = tableLegend(commonSdk.LastNumberCalculation, commonSdk.MaxCalculation)

func bucketYAxis(unit string) timeSeriesPanel.Option {
	return timeSeriesPanel.WithYAxis(timeSeriesPanel.YAxis{
		Format: &commonSdk.Format{Unit: &unit},
	})
}

// bucketStackedOptions renders storage breakdowns as stacked areas from 0.
// Extra options override these defaults.
func bucketStackedOptions(unit string, extra ...timeSeriesPanel.Option) panel.Option {
	return timeSeriesChartFromZero(append([]timeSeriesPanel.Option{
		lastMaxLegend,
		bucketYAxis(unit),
		timeSeriesPanel.WithVisual(timeSeriesPanel.Visual{
			Display:     "line",
			Palette:     &timeSeriesPanel.Palette{Mode: timeSeriesPanel.AutoMode},
			LineWidth:   1,
			AreaOpacity: 0.2,
			Stack:       timeSeriesPanel.AllStack,
		}),
	}, extra...)...)
}

func bucketLineOptions(unit string, legend timeSeriesPanel.Option) panel.Option {
	return timeSeriesChartFromZero(legend, bucketYAxis(unit), lineVisual(0.1))
}

// Dashboard Guide

const thanosBucketGuideText = `### Thanos Object Storage Capacity & Retention

This dashboard shows the capacity, growth, and retention health of the Thanos object storage bucket that holds the long-term metrics of all managed clusters. The data comes from the bucket inspector of the ` + "`observability-metrics-inspector`" + ` hub service, enabled through ` + "`spec.capabilities.platform.metrics.inspector.enabled`" + ` in the MultiClusterObservability resource. The inspector reads the ` + "`meta.json`" + ` file of every block in the bucket.

#### How Metrics Reach the Bucket

* **Blocks:** Thanos Receive cuts its in-memory TSDB head into immutable 2-hour **blocks** and uploads them to object storage. A block contains compressed samples (` + "`chunks/`" + `), an ` + "`index`" + `, and a ` + "`meta.json`" + ` describing its time range, compaction level, and resolution.
* **Thanos Compactor:** Merges contiguous blocks into larger ones, creates **5m** and **1h** downsampled copies of older data, and enforces retention by marking expired blocks for deletion before purging them.

#### Key Concepts

* **Resolution tiers:** ` + "`raw`" + ` blocks keep every sample. ` + "`5m`" + ` and ` + "`1h`" + ` blocks hold pre-computed aggregates for fast long-range queries and long-term capacity planning.
* **Raw storage burn rate:** Post-compaction growth rate of raw data, measured on the blocks aged 24 hours to 7 days. Younger blocks are excluded because they still contain duplicate receiver replicas that the compactor has not merged yet.
* **Steady-state capacity forecast:** Projected total bucket size once every resolution tier reaches its retention limit and the compactor deletes data as fast as it arrives: the sum of each tier's burn rate multiplied by its retention. It assumes the current fleet and metric volume stay constant, reacts to sustained bursts about 24 hours after they happen, and is **not reported (no data) when any tier has unlimited retention (0d)**.
* **Saturation:** Age of the oldest block divided by the configured retention. Values above 100% are expected: blocks are only deleted once their whole time range has expired, and marked blocks wait for the deletion delay (typically 48 hours) before being purged.

#### Quick Triage

1. **Is storage growing faster than expected?** Check the raw storage burn rate and compare it with the Metrics Cardinality dashboards to find high-cardinality or high-churn series.
2. **Has retention stabilized?** When saturation approaches 100% for a tier, its storage stops growing.
3. **Are compaction and downsampling healthy?** Verify that 5m and 1h tiers exist and that blocks marked for deletion are regularly purged. A growing deletion queue suggests compactor issues.
4. **Is the inventory complete?** Blocks with unreadable metadata make the storage and capacity panels under-report.`

func ThanosBucketGuide() panelgroup.Option {
	return panelgroup.AddPanel("Dashboard Guide",
		markdownPanel.Markdown(thanosBucketGuideText),
	)
}

// Capacity & Ingestion Overview

func BucketTotalStorage(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Total Bucket Storage",
		panel.Description("Total size of all TSDB blocks in object storage."),
		bucketStatOptions(dashboards.BytesUnit),
		addBucketQuery(datasourceName, "TotalStorage"),
	)
}

func BucketTotalBlocks(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Total Stored Blocks",
		panel.Description("Total number of TSDB blocks across all resolution tiers."),
		bucketStatOptions(dashboards.DecimalUnit),
		addBucketQuery(datasourceName, "TotalBlocks"),
	)
}

func BucketRawBurnRate(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Raw Storage Burn Rate",
		panel.Description("Post-compaction growth rate of raw data, measured on the active blocks aged 24 hours to 7 days."),
		bucketStatOptions(dashboards.BytesPerSecondsUnit),
		addBucketQuery(datasourceName, "RawBurnRate"),
	)
}

func BucketSteadyStateForecast(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Steady-State Capacity Forecast",
		panel.Description("Projected total bucket size once every resolution tier reaches its retention limit. No data means that at least one tier has unlimited retention (0d), so storage is unbounded."),
		bucketStatOptions(dashboards.BytesUnit),
		addBucketQuery(datasourceName, "SteadyStateStorage"),
	)
}

// Retention & Saturation Status

func BucketRetentionTable(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Retention & Saturation by Resolution Tier",
		panel.Description("Age of the oldest block compared to the configured retention for each resolution tier. Saturation above 100% is expected: blocks are only deleted once their whole time range has expired, after the deletion delay."),
		tablePanel.Table(
			tablePanel.WithColumnSettings([]tablePanel.ColumnSettings{
				hiddenTimestampColumn(),
				{Name: "resolution", Header: "Resolution Tier", EnableSorting: true},
				{
					Name:          "value #1",
					Header:        "Oldest Block Age",
					Align:         tablePanel.RightAlign,
					EnableSorting: true,
					Format:        &commonSdk.Format{Unit: &daysUnit, DecimalPlaces: 1},
				},
				{
					Name:          "value #2",
					Header:        "Configured Retention",
					Align:         tablePanel.RightAlign,
					EnableSorting: true,
					Format:        &commonSdk.Format{Unit: &daysUnit, DecimalPlaces: 1},
					CellSettings: []tablePanel.CellSettings{
						{
							Condition: tablePanel.Condition{Kind: tablePanel.ValueConditionKind, Spec: tablePanel.ValueConditionSpec{Value: "0"}},
							Text:      "Unlimited",
						},
					},
				},
				percentColumn("value #3", "Saturation"),
				{
					Name:          "value #4",
					Header:        "Blocks Pending Deletion",
					Align:         tablePanel.RightAlign,
					EnableSorting: true,
					Format:        &commonSdk.Format{Unit: &dashboards.DecimalUnit, DecimalPlaces: 0},
				},
			}),
			mergeAndJoinBy("resolution"),
			tablePanel.WithDensity("compact"),
		),
		addBucketQuery(datasourceName, "OldestBlockAgeDays"),
		addBucketQuery(datasourceName, "ConfiguredRetentionDays"),
		addBucketQuery(datasourceName, "RetentionSaturation"),
		addBucketQuery(datasourceName, "PendingDeletionBlocksByResolution"),
	)
}

func BucketPruningQueueBlocks(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Blocks Pending Deletion",
		panel.Description("Blocks marked for deletion, waiting to be purged by Thanos Compactor after the deletion delay (typically 48 hours)."),
		bucketStatOptions(dashboards.DecimalUnit),
		addBucketQuery(datasourceName, "PendingDeletionBlocks"),
	)
}

func BucketPruningQueueStorage(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Storage Pending Deletion",
		panel.Description("Size of the blocks marked for deletion, waiting to be purged by Thanos Compactor."),
		bucketStatOptions(dashboards.BytesUnit),
		addBucketQuery(datasourceName, "PendingDeletionStorage"),
	)
}

// Storage Footprint Breakdown

func BucketStorageByResolution(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Storage by Resolution Tier",
		panel.Description("Storage grouped by resolution tier. Zero means that downsampling has not produced blocks for the tier yet."),
		bucketStackedOptions(dashboards.BytesUnit, fixedColors("#5794F2", "#FF9830", "#B877D9")),
		addBucketQuery(datasourceName, "StorageRaw", query.SeriesNameFormat("raw")),
		addBucketQuery(datasourceName, "Storage5m", query.SeriesNameFormat("5m downsampled")),
		addBucketQuery(datasourceName, "Storage1h", query.SeriesNameFormat("1h downsampled")),
	)
}

func BucketStorageByAge(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Storage by Block Age",
		panel.Description("Storage grouped by block age, from the most recent to the oldest data."),
		bucketStackedOptions(dashboards.BytesUnit, fixedColors("#73BF69", "#FADE2A", "#FF9830", "#F2495C", "#8F3BB8")),
		addBucketQuery(datasourceName, "StorageAge0To7d", query.SeriesNameFormat("0 - 7 days")),
		addBucketQuery(datasourceName, "StorageAge7To30d", query.SeriesNameFormat("7 - 30 days")),
		addBucketQuery(datasourceName, "StorageAge30To90d", query.SeriesNameFormat("30 - 90 days")),
		addBucketQuery(datasourceName, "StorageAge90To180", query.SeriesNameFormat("90 - 180 days")),
		addBucketQuery(datasourceName, "StorageAge180Plus", query.SeriesNameFormat("180+ days")),
	)
}

func BucketStorageBySource(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Storage by Ingestion Source",
		panel.Description("Storage written by Thanos Receive (metrics forwarded by managed clusters) versus Thanos Ruler (recording and alerting rules evaluated on the hub)."),
		bucketStackedOptions(dashboards.BytesUnit, fixedColors("#5794F2", "#FADE2A")),
		addBucketQuery(datasourceName, "StorageReceive", query.SeriesNameFormat("Managed clusters (receive)")),
		addBucketQuery(datasourceName, "StorageRuler", query.SeriesNameFormat("Hub rules (ruler)")),
	)
}

func BucketStorageByTenant(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Storage by Tenant",
		panel.Description("Storage grouped by Thanos tenant."),
		bucketStackedOptions(dashboards.BytesUnit),
		addBucketQuery(datasourceName, "StorageByTenant", query.SeriesNameFormat("{{tenant_id}}")),
	)
}

// Block Compaction & Inspector Operations

func BucketBlocksActiveVsMarked(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Active vs Marked for Deletion Blocks",
		panel.Description("Number of active blocks and blocks marked for deletion per resolution tier."),
		bucketLineOptions(dashboards.DecimalUnit, tableLegend(commonSdk.LastNumberCalculation)),
		addBucketQuery(datasourceName, "ActiveBlocksByResolution", query.SeriesNameFormat("{{resolution}} (active)")),
		addBucketQuery(datasourceName, "MarkedForDeletionBlocksByResolution", query.SeriesNameFormat("{{resolution}} (marked for deletion)")),
	)
}

func BucketSyncDuration(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Bucket Inspector Sync Duration",
		panel.Description("Duration of the last metadata sync of the bucket inspector against object storage."),
		bucketLineOptions(dashboards.SecondsUnit, tableLegend(commonSdk.LastNumberCalculation, commonSdk.MeanCalculation, commonSdk.MaxCalculation)),
		addBucketQuery(datasourceName, "LastSyncDuration", query.SeriesNameFormat("Sync Duration")),
	)
}

func BucketSkippedBlocks(datasourceName string) panelgroup.Option {
	return panelgroup.AddPanel("Blocks With Unreadable Metadata",
		panel.Description("Blocks whose meta.json is missing or corrupt. A non-zero value means the inventory is incomplete and the storage, block, and capacity panels can under-report. Skipped blocks are retried with exponential backoff."),
		cardinalityStatOptions(1),
		addBucketQuery(datasourceName, "SkippedBlocks"),
	)
}
