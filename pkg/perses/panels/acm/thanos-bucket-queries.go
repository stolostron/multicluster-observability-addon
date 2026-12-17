package acm

import (
	promqlbuilder "github.com/perses/promql-builder"
	"github.com/perses/promql-builder/label"
	"github.com/perses/promql-builder/vector"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// Metrics exposed by the observability-metrics-inspector bucket inspector and
// federated into Thanos by the hub platform metrics collector.
const (
	bucketStorageBytesMetric         = "thanos_bucket_storage_bytes"
	bucketBlocksMetric               = "thanos_bucket_blocks"
	bucketBurnRateMetric             = "thanos_bucket_burn_rate_bytes_per_second"
	bucketSteadyStateMetric          = "thanos_bucket_projected_steady_state_bytes"
	bucketRetentionMetric            = "thanos_bucket_configured_retention_seconds"
	bucketOldestBlockMetric          = "thanos_bucket_oldest_block_timestamp_seconds"
	bucketLastSyncDurationMetric     = "thanos_bucket_last_sync_duration_seconds"
	bucketSkippedBlocksMetric        = "thanos_bucket_skipped_blocks"
	secondsPerDay                int = 86400
)

func bucketVector(metric string, matchers ...*labels.Matcher) *parser.VectorSelector {
	return vector.New(vector.WithMetricName(metric), vector.WithLabelMatchers(matchers...))
}

// dedupInspector drops the scrape target labels so that a restarted inspector
// pod does not briefly double the reported values.
func dedupInspector(v *parser.VectorSelector) parser.Expr {
	return promqlbuilder.Max(v).Without("pod", "instance")
}

// bucketSum builds: sum(max without (pod, instance) (metric{matchers}))
func bucketSum(metric string, matchers ...*labels.Matcher) parser.Expr {
	return promqlbuilder.Sum(dedupInspector(bucketVector(metric, matchers...)))
}

// bucketSumOrZero builds: sum(max without (pod, instance) (metric{matchers})) or vector(0)
func bucketSumOrZero(metric string, matchers ...*labels.Matcher) parser.Expr {
	return promqlbuilder.Or(bucketSum(metric, matchers...), promqlbuilder.Vector(0))
}

func bucketSumByResolution(metric string, matchers ...*labels.Matcher) parser.Expr {
	return promqlbuilder.Sum(dedupInspector(bucketVector(metric, matchers...))).By("resolution")
}

func retentionByResolution() parser.Expr {
	return promqlbuilder.Max(bucketVector(bucketRetentionMetric)).By("resolution")
}

// zeroForEveryResolution builds: 0 * max by (resolution) (retention), so that
// tiers without any block yet still get a row in the retention table.
func zeroForEveryResolution() parser.Expr {
	return promqlbuilder.Mul(promqlbuilder.NewNumber(0), retentionByResolution())
}

func orZeroByResolution(expr parser.Expr) parser.Expr {
	return promqlbuilder.Or(expr, zeroForEveryResolution()).On("resolution")
}

// The builder does not add parentheses on its own, so they are explicit
// wherever operator precedence would otherwise change the meaning.
func oldestBlockAgeSeconds() parser.Expr {
	return promqlbuilder.Parenthesis(
		promqlbuilder.Sub(promqlbuilder.Time(), promqlbuilder.Min(bucketVector(bucketOldestBlockMetric)).By("resolution")),
	)
}

func markedForDeletion(v string) *labels.Matcher {
	return label.New("marked_for_deletion").Equal(v)
}

var ThanosBucketQueries = map[string]parser.Expr{
	// Capacity & Ingestion Overview
	"TotalStorage":       bucketSum(bucketStorageBytesMetric),
	"TotalBlocks":        bucketSum(bucketBlocksMetric),
	"RawBurnRate":        bucketSum(bucketBurnRateMetric, label.New("resolution").Equal("raw")),
	"SteadyStateStorage": bucketSum(bucketSteadyStateMetric),

	// Retention & Saturation Status
	"OldestBlockAgeDays": promqlbuilder.Div(
		promqlbuilder.Parenthesis(orZeroByResolution(oldestBlockAgeSeconds())),
		promqlbuilder.NewNumber(float64(secondsPerDay)),
	),
	"ConfiguredRetentionDays": promqlbuilder.Div(retentionByResolution(), promqlbuilder.NewNumber(float64(secondsPerDay))),
	"RetentionSaturation": orZeroByResolution(promqlbuilder.ClampMin(
		promqlbuilder.Div(
			oldestBlockAgeSeconds(),
			promqlbuilder.Max(promqlbuilder.Gtr(bucketVector(bucketRetentionMetric), promqlbuilder.NewNumber(0))).By("resolution"),
		),
		0,
	)),
	"PendingDeletionBlocksByResolution": orZeroByResolution(bucketSumByResolution(bucketBlocksMetric, markedForDeletion("true"))),
	"PendingDeletionBlocks":             bucketSumOrZero(bucketBlocksMetric, markedForDeletion("true")),
	"PendingDeletionStorage":            bucketSumOrZero(bucketStorageBytesMetric, markedForDeletion("true")),

	// Storage Footprint Breakdown
	"StorageRaw":        bucketSumOrZero(bucketStorageBytesMetric, label.New("resolution").Equal("raw")),
	"Storage5m":         bucketSumOrZero(bucketStorageBytesMetric, label.New("resolution").Equal("5m")),
	"Storage1h":         bucketSumOrZero(bucketStorageBytesMetric, label.New("resolution").Equal("1h")),
	"StorageAge0To7d":   bucketSumOrZero(bucketStorageBytesMetric, label.New("age_tier").Equal("0_to_7d")),
	"StorageAge7To30d":  bucketSumOrZero(bucketStorageBytesMetric, label.New("age_tier").Equal("7d_to_30d")),
	"StorageAge30To90d": bucketSumOrZero(bucketStorageBytesMetric, label.New("age_tier").Equal("30d_to_90d")),
	"StorageAge90To180": bucketSumOrZero(bucketStorageBytesMetric, label.New("age_tier").Equal("90d_to_180d")),
	"StorageAge180Plus": bucketSumOrZero(bucketStorageBytesMetric, label.New("age_tier").Equal("180d_plus")),
	"StorageReceive":    bucketSumOrZero(bucketStorageBytesMetric, label.New("producer").Equal("receive")),
	"StorageRuler":      bucketSumOrZero(bucketStorageBytesMetric, label.New("producer").Equal("ruler")),
	"StorageByTenant":   promqlbuilder.Sum(dedupInspector(bucketVector(bucketStorageBytesMetric))).By("tenant_id"),

	// Block Compaction & Inspector Operations
	"ActiveBlocksByResolution":            bucketSumByResolution(bucketBlocksMetric, markedForDeletion("false")),
	"MarkedForDeletionBlocksByResolution": bucketSumByResolution(bucketBlocksMetric, markedForDeletion("true")),
	"LastSyncDuration":                    dedupInspector(bucketVector(bucketLastSyncDurationMetric)),
	"SkippedBlocks":                       bucketSumOrZero(bucketSkippedBlocksMetric),
}
