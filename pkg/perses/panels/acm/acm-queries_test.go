package acm

import (
	"fmt"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/promql/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestACMCommonPanelQueriesCPUHaveClusterFilter(t *testing.T) {
	keysToCheck := []string{
		"CPUUtilization",
		"CPUOverestimation",
	}

	for _, key := range keysToCheck {
		t.Run(key, func(t *testing.T) {
			expr, ok := ACMCommonPanelQueries[key]
			require.True(t, ok, "ACMCommonPanelQueries[%q] not found", key)

			promql := expr.Pretty(0)
			assert.Contains(t, promql, `node_cpu_seconds_total:mode_idle:avg_rate5m{cluster="$cluster"}`,
				"ACMCommonPanelQueries[%q] idle CPU metric is missing cluster=\"$cluster\" label matcher; got: %s", key, promql)
		})
	}
}

func parseQuery(t *testing.T, expr parser.Expr) parser.Expr {
	t.Helper()
	parsed, err := parser.NewParser(parser.Options{}).ParseExpr(expr.Pretty(0))
	require.NoError(t, err, "query does not parse: %s", expr.Pretty(0))
	return parsed
}

func TestCardinalityAndBucketQueriesAreValidPromQL(t *testing.T) {
	for _, queries := range []map[string]parser.Expr{CardinalityQueries, ThanosBucketQueries} {
		for key, expr := range queries {
			t.Run(key, func(t *testing.T) {
				parseQuery(t, expr)
			})
		}
	}
}

// TestQueriesOperatorPrecedence parses the rendered queries that mix binary
// operators and checks their structure with every binary operation explicitly
// parenthesized. The query builder never adds parentheses on its own, so a
// missing promqlbuilder.Parenthesis silently changes the meaning of the
// rendered query while it remains valid PromQL.
func TestQueriesOperatorPrecedence(t *testing.T) {
	const (
		oldest    = `min without=false[resolution] (thanos_bucket_oldest_block_timestamp_seconds)`
		retention = `max without=false[resolution] (thanos_bucket_configured_retention_seconds)`
		clusterX  = `sum without=false[cluster] (label_replace(cardinality_estimate{group_by_keys="cluster"}, "cluster", "$1", "by_cluster", "(.*)"))`
	)
	tests := []struct {
		name     string
		expr     parser.Expr
		expected string
	}{
		{
			name:     "OldestBlockAgeDays",
			expr:     ThanosBucketQueries["OldestBlockAgeDays"],
			expected: `(((time() - ` + oldest + `) or on=true[resolution] card=many-to-many include=[] (0 * ` + retention + `)) / 86400)`,
		},
		{
			name: "RetentionSaturation",
			expr: ThanosBucketQueries["RetentionSaturation"],
			expected: `(clamp_min(((time() - ` + oldest + `) / max without=false[resolution] ((thanos_bucket_configured_retention_seconds > 0))), 0)` +
				` or on=true[resolution] card=many-to-many include=[] (0 * ` + retention + `))`,
		},
		{
			name:     "ClusterCardinality7dTrend",
			expr:     CardinalityQueries["ClusterCardinality7dTrend"],
			expected: `((` + clusterX + ` / sum without=false[cluster] (label_replace(cardinality_estimate{group_by_keys="cluster"} offset 1w, "cluster", "$1", "by_cluster", "(.*)"))) - 1)`,
		},
		{
			name: "ClusterOutliersTable",
			expr: CardinalityQueries["ClusterOutliersTable"],
			expected: `(` + clusterX + ` > on=true[] card=many-to-one include=[] (avg without=false[] (` + clusterX + `)` +
				` + (3 * stddev without=false[] (` + clusterX + `))))`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, explicitPrecedence(parseQuery(t, tc.expr)))
		})
	}
}

func explicitPrecedence(expr parser.Expr) string {
	switch e := expr.(type) {
	case *parser.ParenExpr:
		return explicitPrecedence(e.Expr)
	case *parser.BinaryExpr:
		op := e.Op.String()
		if e.ReturnBool {
			op += " bool"
		}
		if vm := e.VectorMatching; vm != nil && (vm.On || len(vm.MatchingLabels) > 0 || vm.Card == parser.CardManyToOne || vm.Card == parser.CardOneToMany) {
			op += fmt.Sprintf(" on=%t%v card=%s include=%v", vm.On, vm.MatchingLabels, vm.Card, vm.Include)
		}
		return "(" + explicitPrecedence(e.LHS) + " " + op + " " + explicitPrecedence(e.RHS) + ")"
	case *parser.Call:
		args := make([]string, 0, len(e.Args))
		for _, a := range e.Args {
			args = append(args, explicitPrecedence(a))
		}
		return e.Func.Name + "(" + strings.Join(args, ", ") + ")"
	case *parser.AggregateExpr:
		param := ""
		if e.Param != nil {
			param = explicitPrecedence(e.Param) + ", "
		}
		return fmt.Sprintf("%s without=%t%v (%s%s)", e.Op, e.Without, e.Grouping, param, explicitPrecedence(e.Expr))
	case *parser.UnaryExpr:
		return e.Op.String() + explicitPrecedence(e.Expr)
	default:
		return e.String()
	}
}

func TestCardinalityQueriesDoNotUseLegacyRecordingRules(t *testing.T) {
	for key, expr := range CardinalityQueries {
		assert.NotContains(t, expr.String(), ":cardinality", "query %q still uses a legacy cardinality recording rule", key)
	}
}

func TestCardinalityQueriesTargetInspectorStreams(t *testing.T) {
	tests := []struct {
		key      string
		contains []string
	}{
		{"FleetTotalCardinality", []string{`cardinality_estimate{group_by_keys="cluster"}`}},
		{"PeakClusterChurn", []string{`cardinality_churn_ratio{group_by_keys="cluster"}`}},
		{"ClusterCardinalityNow", []string{`group_by_keys="cluster"`, `"cluster", "$1", "by_cluster"`}},
		{"ClusterCardinality7dTrend", []string{`offset 1w`, `- 1`}},
		{"ClusterCardinalityShare", []string{`/ scalar(sum(cardinality_estimate{group_by_keys="cluster"}))`}},
		{"MetricCardinalityNow", []string{`group_by_keys="__name__"`, `"metric_name", "$1", "by__name__"`}},
		{"MetricChurnNow", []string{`cardinality_churn_ratio{group_by_keys="__name__"}`}},
		{"ClusterByNamespaceTable", []string{`by_cluster="$cluster"`, `group_by_keys="cluster,namespace"`, `"namespace", "$1", "by_namespace"`}},
		{"ClusterByNamespaceChurn", []string{`cardinality_churn_ratio{by_cluster="$cluster",group_by_keys="cluster,namespace"}`}},
		{"ClusterNonNamespacedOverTime", []string{`by_namespace=""`}},
		{"NameByClusterTable", []string{`by__name__="$metric_name"`, `group_by_keys="cluster,__name__"`, `"cluster", "$1", "by_cluster"`}},
		{"NameByClusterChurn", []string{`cardinality_churn_ratio{by__name__="$metric_name",group_by_keys="cluster,__name__"}`}},
	}

	for _, tc := range tests {
		t.Run(tc.key, func(t *testing.T) {
			expr, ok := CardinalityQueries[tc.key]
			require.True(t, ok, "CardinalityQueries[%q] not found", tc.key)
			for _, want := range tc.contains {
				assert.Contains(t, expr.String(), want)
			}
		})
	}
}

func TestCardinalityOutlierQueriesCompareAgainstFleetDistribution(t *testing.T) {
	for _, key := range []string{"ClusterOutliersTable", "MetricOutliersTable"} {
		t.Run(key, func(t *testing.T) {
			q := CardinalityQueries[key].String()
			assert.Contains(t, q, "> on () group_left ()")
			assert.Contains(t, q, "+ 3 * stddev(")
		})
	}
}

// Arithmetic operators drop __name__, so share-of-total queries grouped by
// metric must use a regular label to keep one row per metric.
func TestCardinalityPerMetricShareQueriesKeepMetricLabel(t *testing.T) {
	for _, key := range []string{"ClusterInPodTable", "ClusterInPodShare", "ClusterInPodOverTime"} {
		t.Run(key, func(t *testing.T) {
			q := CardinalityQueries[key].String()
			assert.Contains(t, q, "count by (metric_name)")
			assert.NotContains(t, q, "by (__name__)")
		})
	}
}

func TestThanosBucketQueries(t *testing.T) {
	tests := []struct {
		key      string
		contains []string
	}{
		{"TotalStorage", []string{`sum(max without (pod, instance) (thanos_bucket_storage_bytes))`}},
		{"RawBurnRate", []string{`thanos_bucket_burn_rate_bytes_per_second{resolution="raw"}`}},
		{"SteadyStateStorage", []string{`thanos_bucket_projected_steady_state_bytes`}},
		{"StorageByTenant", []string{`sum by (tenant_id)`, `thanos_bucket_storage_bytes`}},
		{"StorageAge180Plus", []string{`age_tier="180d_plus"`, `or vector(0)`}},
		{"StorageRuler", []string{`producer="ruler"`}},
		{"ActiveBlocksByResolution", []string{`sum by (resolution)`, `thanos_bucket_blocks{marked_for_deletion="false"}`}},
		{"MarkedForDeletionBlocksByResolution", []string{`thanos_bucket_blocks{marked_for_deletion="true"}`}},
		{"OldestBlockAgeDays", []string{`time() - min by (resolution) (thanos_bucket_oldest_block_timestamp_seconds)`, `or on (resolution)`, `/ 86400`}},
		{"RetentionSaturation", []string{`clamp_min(`, `thanos_bucket_configured_retention_seconds > 0`}},
		{"PendingDeletionBlocksByResolution", []string{`or on (resolution) 0 * max by (resolution) (thanos_bucket_configured_retention_seconds)`}},
	}

	for _, tc := range tests {
		t.Run(tc.key, func(t *testing.T) {
			expr, ok := ThanosBucketQueries[tc.key]
			require.True(t, ok, "ThanosBucketQueries[%q] not found", tc.key)
			for _, want := range tc.contains {
				assert.Contains(t, expr.String(), want)
			}
		})
	}
}
