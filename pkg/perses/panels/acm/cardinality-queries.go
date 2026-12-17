package acm

import (
	"time"

	promqlbuilder "github.com/perses/promql-builder"
	"github.com/perses/promql-builder/label"
	"github.com/perses/promql-builder/matrix"
	"github.com/perses/promql-builder/vector"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// Metrics pushed by the observability-metrics-inspector service. Each stream is
// identified by group_by_keys, and every grouping key k is exposed as a by_<k>
// label (by__name__ for the metric name).
const (
	cardinalityEstimateMetric = "cardinality_estimate"
	cardinalityChurnMetric    = "cardinality_churn_ratio"

	streamCluster          = "cluster"
	streamName             = "__name__"
	streamClusterNamespace = "cluster,namespace"
	streamClusterName      = "cluster,__name__"
)

// Reusable sub-expressions

func inspectorVector(metric, stream string, matchers ...*labels.Matcher) *parser.VectorSelector {
	return vector.New(
		vector.WithMetricName(metric),
		vector.WithLabelMatchers(append([]*labels.Matcher{label.New("group_by_keys").Equal(stream)}, matchers...)...),
	)
}

func estimateVector(stream string, matchers ...*labels.Matcher) *parser.VectorSelector {
	return inspectorVector(cardinalityEstimateMetric, stream, matchers...)
}

func churnVector(stream string, matchers ...*labels.Matcher) *parser.VectorSelector {
	return inspectorVector(cardinalityChurnMetric, stream, matchers...)
}

func withOffset7d(v *parser.VectorSelector) *parser.VectorSelector {
	v.OriginalOffset = 7 * 24 * time.Hour
	return v
}

func avgOverTime(v *parser.VectorSelector, rng string) *parser.Call {
	return promqlbuilder.AvgOverTime(matrix.New(v, matrix.WithRangeAsString(rng)))
}

func maxOverTime(v *parser.VectorSelector, rng string) *parser.Call {
	return promqlbuilder.MaxOverTime(matrix.New(v, matrix.WithRangeAsString(rng)))
}

// renameLabel copies the inspector by_<key> label to a user facing label name
// so that the drill-down links and series names match the rest of the fleet
// dashboards.
func renameLabel(expr parser.Expr, dst, src string) *parser.Call {
	return promqlbuilder.LabelReplace(expr, dst, "$1", src, "(.*)")
}

func sumBy(expr parser.Expr, by string) parser.Expr {
	return promqlbuilder.Sum(expr).By(by)
}

// sumRenamedBy builds: sum by (dst) (label_replace(expr, dst, "$1", src, "(.*)"))
func sumRenamedBy(expr parser.Expr, dst, src string) parser.Expr {
	return sumBy(renameLabel(expr, dst, src), dst)
}

// shareOfTotal builds: part / scalar(total)
func shareOfTotal(part, total parser.Expr) parser.Expr {
	return promqlbuilder.Div(part, promqlbuilder.Scalar(total))
}

// trend7d builds: now / now offset 7d - 1
func trend7d(now, sevenDaysAgo parser.Expr) parser.Expr {
	return promqlbuilder.Sub(promqlbuilder.Div(now, sevenDaysAgo), promqlbuilder.NewNumber(1))
}

// outlierExpr builds: x > on() group_left() (avg(x) + 3 * stddev(x))
func outlierExpr(x func() parser.Expr) parser.Expr {
	return promqlbuilder.Gtr(
		x(),
		promqlbuilder.Add(
			promqlbuilder.Avg(x()),
			promqlbuilder.Mul(promqlbuilder.NewNumber(3), promqlbuilder.Stddev(x())),
		),
	).On().GroupLeft()
}

func clusterEstimateNow() parser.Expr {
	return sumRenamedBy(estimateVector(streamCluster), "cluster", "by_cluster")
}

func metricEstimateNow() parser.Expr {
	return sumRenamedBy(estimateVector(streamName), "metric_name", "by__name__")
}

func allSeriesVector(matchers ...*labels.Matcher) *parser.VectorSelector {
	return vector.New(vector.WithLabelMatchers(
		append([]*labels.Matcher{label.New("__name__").EqualRegexp(".+")}, matchers...)...,
	))
}

func namedSeriesVector(metricName string, matchers ...*labels.Matcher) *parser.VectorSelector {
	return vector.New(vector.WithLabelMatchers(
		append([]*labels.Matcher{label.New("__name__").Equal(metricName)}, matchers...)...,
	))
}

// countByMetricName counts series per metric name. The name is copied to a
// metric_name label because arithmetic operators drop __name__, which would
// otherwise collapse every row of the share-of-total query.
func countByMetricName(v *parser.VectorSelector) parser.Expr {
	return promqlbuilder.Count(promqlbuilder.LabelReplace(v, "metric_name", "$1", "__name__", "(.+)")).By("metric_name")
}

func podSeriesInNamespace() *parser.VectorSelector {
	return allSeriesVector(label.New("namespace").Equal("$namespace"), label.New("cluster").Equal("$cluster"))
}

func seriesInPod() *parser.VectorSelector {
	return allSeriesVector(
		label.New("cluster").Equal("$cluster"),
		label.New("namespace").Equal("$namespace"),
		label.New("pod").Equal("$pod"),
	)
}

func metricSeriesInCluster() *parser.VectorSelector {
	return namedSeriesVector("$metric_name", label.New("cluster").Equal("$cluster"))
}

func metricSeriesInNamespace() *parser.VectorSelector {
	return namedSeriesVector("$metric_name", label.New("cluster").Equal("$cluster"), label.New("namespace").Equal("$namespace"))
}

func clusterNamespaceEstimate(matchers ...*labels.Matcher) *parser.VectorSelector {
	return estimateVector(streamClusterNamespace, append([]*labels.Matcher{label.New("by_cluster").Equal("$cluster")}, matchers...)...)
}

func clusterNamespaceChurn(matchers ...*labels.Matcher) *parser.VectorSelector {
	return churnVector(streamClusterNamespace, append([]*labels.Matcher{label.New("by_cluster").Equal("$cluster")}, matchers...)...)
}

func clusterMetricEstimate(matchers ...*labels.Matcher) *parser.VectorSelector {
	return estimateVector(streamClusterName, append([]*labels.Matcher{label.New("by__name__").Equal("$metric_name")}, matchers...)...)
}

func clusterMetricChurn(matchers ...*labels.Matcher) *parser.VectorSelector {
	return churnVector(streamClusterName, append([]*labels.Matcher{label.New("by__name__").Equal("$metric_name")}, matchers...)...)
}

var CardinalityQueries = map[string]parser.Expr{
	// Overview - Fleet
	"FleetTotalCardinality":         promqlbuilder.Sum(avgOverTime(estimateVector(streamCluster), "5m")),
	"FleetTotalCardinalityOverTime": promqlbuilder.Sum(avgOverTime(estimateVector(streamCluster), "10m")),
	"MonitoredClusters":             promqlbuilder.Count(promqlbuilder.Group(estimateVector(streamCluster)).By("by_cluster")),
	"PeakClusterChurn":              promqlbuilder.Max(maxOverTime(churnVector(streamCluster), "15m")),
	"PeakClusterChurnOverTime":      promqlbuilder.Max(avgOverTime(churnVector(streamCluster), "5m")),
	// Cardinality-weighted average of the per-cluster churn ratios.
	"FleetWeightedChurnOverTime": promqlbuilder.Div(
		promqlbuilder.Sum(promqlbuilder.Mul(
			promqlbuilder.Max(avgOverTime(churnVector(streamCluster), "5m")).By("by_cluster"),
			promqlbuilder.Max(avgOverTime(estimateVector(streamCluster), "5m")).By("by_cluster"),
		)),
		promqlbuilder.Sum(promqlbuilder.Max(avgOverTime(estimateVector(streamCluster), "5m")).By("by_cluster")),
	),

	// Overview - Outliers
	"ClusterOutliersCount": promqlbuilder.Count(outlierExpr(clusterEstimateNow)),
	"ClusterOutliersTable": outlierExpr(clusterEstimateNow),
	"MetricOutliersCount":  promqlbuilder.Count(outlierExpr(metricEstimateNow)),
	"MetricOutliersTable":  outlierExpr(metricEstimateNow),

	// Overview - Churn triage
	"TopChurningClusters": promqlbuilder.TopK(
		sumRenamedBy(maxOverTime(churnVector(streamCluster), "15m"), "cluster", "by_cluster"),
		10,
	),

	// Overview - Cluster Cardinality
	"ClusterCardinalityOverTime": promqlbuilder.TopK(
		sumRenamedBy(avgOverTime(estimateVector(streamCluster), "15m"), "cluster", "by_cluster"),
		8,
	),
	"ClusterCardinalityNow":   clusterEstimateNow(),
	"ClusterCardinalityShare": shareOfTotal(clusterEstimateNow(), promqlbuilder.Sum(estimateVector(streamCluster))),
	"ClusterCardinality7dTrend": trend7d(
		clusterEstimateNow(),
		sumRenamedBy(withOffset7d(estimateVector(streamCluster)), "cluster", "by_cluster"),
	),
	"ClusterChurnNow": sumRenamedBy(maxOverTime(churnVector(streamCluster), "15m"), "cluster", "by_cluster"),

	// Overview - Metric Cardinality
	"MetricCardinalityOverTime": promqlbuilder.TopK(
		sumRenamedBy(avgOverTime(estimateVector(streamName), "15m"), "metric_name", "by__name__"),
		8,
	),
	"MetricCardinalityNow":   metricEstimateNow(),
	"MetricCardinalityShare": shareOfTotal(metricEstimateNow(), promqlbuilder.Sum(estimateVector(streamName))),
	"MetricCardinality7dTrend": trend7d(
		metricEstimateNow(),
		sumRenamedBy(withOffset7d(estimateVector(streamName)), "metric_name", "by__name__"),
	),
	"MetricChurnNow": sumRenamedBy(maxOverTime(churnVector(streamName), "15m"), "metric_name", "by__name__"),

	// Cluster Dashboard - Namespace estimates
	"ClusterByNamespaceOverTime": promqlbuilder.TopK(
		sumRenamedBy(avgOverTime(clusterNamespaceEstimate(label.New("by_namespace").NotEqual("")), "15m"), "namespace", "by_namespace"),
		8,
	),
	"ClusterNonNamespacedOverTime": promqlbuilder.Sum(
		avgOverTime(clusterNamespaceEstimate(label.New("by_namespace").Equal("")), "15m"),
	),
	"ClusterNamespaceChurnOverTime": promqlbuilder.TopK(
		sumRenamedBy(avgOverTime(clusterNamespaceChurn(label.New("by_namespace").NotEqual("")), "15m"), "namespace", "by_namespace"),
		8,
	),
	"ClusterByNamespaceTable": sumRenamedBy(clusterNamespaceEstimate(), "namespace", "by_namespace"),
	"ClusterByNamespaceShare": shareOfTotal(
		sumRenamedBy(clusterNamespaceEstimate(), "namespace", "by_namespace"),
		promqlbuilder.Sum(clusterNamespaceEstimate()),
	),
	"ClusterByNamespaceChurn": sumRenamedBy(maxOverTime(clusterNamespaceChurn(), "15m"), "namespace", "by_namespace"),

	// Cluster Dashboard - By Pod (exact TSDB count)
	"ClusterByPodOverTime": promqlbuilder.TopK(
		promqlbuilder.Count(
			allSeriesVector(
				label.New("namespace").Equal("$namespace"),
				label.New("cluster").Equal("$cluster"),
				label.New("pod").NotEqual(""),
			),
		).By("pod"),
		8,
	),
	"ClusterNoPodOverTime": promqlbuilder.Count(
		allSeriesVector(
			label.New("namespace").Equal("$namespace"),
			label.New("cluster").Equal("$cluster"),
			label.New("pod").Equal(""),
		),
	),
	"ClusterByPodTable": promqlbuilder.Count(podSeriesInNamespace()).By("pod"),
	"ClusterByPodShare": shareOfTotal(
		promqlbuilder.Count(podSeriesInNamespace()).By("pod"),
		promqlbuilder.Count(podSeriesInNamespace()),
	),

	// Cluster Dashboard - In Pod (by metric name, exact TSDB count)
	"ClusterInPodOverTime": promqlbuilder.TopK(countByMetricName(seriesInPod()), 8),
	"ClusterInPodTable":    countByMetricName(seriesInPod()),
	"ClusterInPodShare":    shareOfTotal(countByMetricName(seriesInPod()), promqlbuilder.Count(seriesInPod())),

	// Cluster Dashboard - Raw Timeseries
	"ClusterRawTimeseries": promqlbuilder.TopK(
		namedSeriesVector("$metric_name",
			label.New("cluster").Equal("$cluster"),
			label.New("namespace").Equal("$namespace"),
			label.New("pod").Equal("$pod"),
		),
		100,
	),

	// Name Dashboard - Cluster estimates for metric
	"NameByClusterOverTime": promqlbuilder.TopK(
		sumRenamedBy(avgOverTime(clusterMetricEstimate(), "15m"), "cluster", "by_cluster"),
		8,
	),
	"NameClusterChurnOverTime": promqlbuilder.TopK(
		sumRenamedBy(avgOverTime(clusterMetricChurn(label.New("by_cluster").NotEqual("")), "15m"), "cluster", "by_cluster"),
		8,
	),
	"NameByClusterTable": sumRenamedBy(clusterMetricEstimate(), "cluster", "by_cluster"),
	"NameByClusterShare": shareOfTotal(
		sumRenamedBy(clusterMetricEstimate(), "cluster", "by_cluster"),
		promqlbuilder.Sum(clusterMetricEstimate()),
	),
	"NameByClusterChurn": sumRenamedBy(maxOverTime(clusterMetricChurn(), "15m"), "cluster", "by_cluster"),

	// Name Dashboard - By Namespace (exact TSDB count)
	"NameByNamespaceOverTime": promqlbuilder.TopK(
		promqlbuilder.Count(
			namedSeriesVector("$metric_name",
				label.New("cluster").Equal("$cluster"),
				label.New("namespace").NotEqual(""),
			),
		).By("namespace"),
		8,
	),
	"NameNonNamespacedOverTime": promqlbuilder.Count(
		namedSeriesVector("$metric_name",
			label.New("cluster").Equal("$cluster"),
			label.New("namespace").Equal(""),
		),
	),
	"NameByNamespaceTable": promqlbuilder.Count(metricSeriesInCluster()).By("namespace"),
	"NameByNamespaceShare": shareOfTotal(
		promqlbuilder.Count(metricSeriesInCluster()).By("namespace"),
		promqlbuilder.Count(metricSeriesInCluster()),
	),

	// Name Dashboard - By Pod (exact TSDB count)
	"NameByPodOverTime": promqlbuilder.TopK(
		promqlbuilder.Count(
			namedSeriesVector("$metric_name",
				label.New("cluster").Equal("$cluster"),
				label.New("namespace").Equal("$namespace"),
				label.New("pod").NotEqual(""),
			),
		).By("pod"),
		8,
	),
	"NameNoPodOverTime": promqlbuilder.Count(
		namedSeriesVector("$metric_name",
			label.New("cluster").Equal("$cluster"),
			label.New("namespace").Equal("$namespace"),
			label.New("pod").Equal(""),
		),
	),
	"NameByPodTable": promqlbuilder.Count(metricSeriesInNamespace()).By("pod"),
	"NameByPodShare": shareOfTotal(
		promqlbuilder.Count(metricSeriesInNamespace()).By("pod"),
		promqlbuilder.Count(metricSeriesInNamespace()),
	),

	// Name Dashboard - Raw Timeseries
	"NameRawTimeseries": promqlbuilder.TopK(
		namedSeriesVector("$metric_name",
			label.New("cluster").Equal("$cluster"),
			label.New("namespace").Equal("$namespace"),
			label.New("pod").Equal("$pod"),
		),
		100,
	),
}
