package acm

import (
	"github.com/perses/perses/go-sdk/dashboard"
	panels "github.com/stolostron/multicluster-observability-addon/pkg/perses/panels/acm"
)

func BuildACMThanosBucket(project string, datasource string, _ string) (dashboard.Builder, error) {
	return dashboard.New("acm-thanos-bucket",
		dashboard.ProjectName(project),
		dashboard.Name("Thanos Bucket Store Capacity & Retention"),

		AddCustomPanelGroupCollapsed("Dashboard Guide (Click to Expand)",
			[]GridItem{
				{X: 0, Y: 0, W: 24, H: 14},
			},
			panels.ThanosBucketGuide(),
		),

		AddCustomPanelGroup("Capacity & Ingestion Overview",
			[]GridItem{
				{X: 0, Y: 0, W: 6, H: 4},
				{X: 6, Y: 0, W: 6, H: 4},
				{X: 12, Y: 0, W: 6, H: 4},
				{X: 18, Y: 0, W: 6, H: 4},
			},
			panels.BucketTotalStorage(datasource),
			panels.BucketTotalBlocks(datasource),
			panels.BucketRawBurnRate(datasource),
			panels.BucketSteadyStateForecast(datasource),
		),

		AddCustomPanelGroup("Retention & Saturation Status",
			[]GridItem{
				{X: 0, Y: 0, W: 16, H: 6},
				{X: 16, Y: 0, W: 4, H: 6},
				{X: 20, Y: 0, W: 4, H: 6},
			},
			panels.BucketRetentionTable(datasource),
			panels.BucketPruningQueueBlocks(datasource),
			panels.BucketPruningQueueStorage(datasource),
		),

		AddCustomPanelGroup("Storage Footprint Breakdown",
			[]GridItem{
				{X: 0, Y: 0, W: 12, H: 9},
				{X: 12, Y: 0, W: 12, H: 9},
				{X: 0, Y: 9, W: 12, H: 9},
				{X: 12, Y: 9, W: 12, H: 9},
			},
			panels.BucketStorageByResolution(datasource),
			panels.BucketStorageByAge(datasource),
			panels.BucketStorageBySource(datasource),
			panels.BucketStorageByTenant(datasource),
		),

		AddCustomPanelGroup("Block Compaction & Inspector Operations",
			[]GridItem{
				{X: 0, Y: 0, W: 12, H: 9},
				{X: 12, Y: 0, W: 12, H: 9},
				{X: 0, Y: 9, W: 6, H: 5},
			},
			panels.BucketBlocksActiveVsMarked(datasource),
			panels.BucketSyncDuration(datasource),
			panels.BucketSkippedBlocks(datasource),
		),
	)
}
