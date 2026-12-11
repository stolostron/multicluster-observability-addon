//go:build promql

// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

// promql_test.go evaluates the generated right-sizing table and limit queries
// with promtool (make test-promql). The build tag keeps this out of go test
// and avoids pulling Prometheus TSDB into the module.

package rightsizing

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	sdkdashboard "github.com/perses/perses/go-sdk/dashboard"
	dashboard "github.com/perses/spec/go/dashboard"
	"github.com/stretchr/testify/require"
)

type promSample struct {
	labels string
	value  string
}

type inputSeries struct {
	selector string
	values   string
}

// TestTableRowFilterWithPromtool checks an all-zero row and a limit-only row stay hidden,
// while a zero request stays visible when usage is above zero.
func TestTableRowFilterWithPromtool(t *testing.T) {
	var body strings.Builder
	body.WriteString("evaluation_interval: 1m\ntests:\n")
	writeTableGroup(t, &body, "workload cpu table", BuildWorkloadRightSizing, "Workload CPU Table", false)
	writeTableGroup(t, &body, "pod cpu table", BuildPodRightSizing, "Pod CPU Table", true)
	runPromtool(t, body.String())
}

// TestUnsetLimitWithPromtool checks a missing limit becomes +Inf, including a recorded request of zero.
func TestUnsetLimitWithPromtool(t *testing.T) {
	var body strings.Builder
	body.WriteString("evaluation_interval: 1m\ntests:\n")
	writeWorkloadLimitGroup(t, &body)
	for _, pod := range []struct {
		name string
		want string
	}{
		{"open", "+.inf"},
		{"zero", "+.inf"},
		{"capped", "4"},
	} {
		writePodLimitGroup(t, &body, pod.name, pod.want)
	}
	runPromtool(t, body.String())
}

// writeTableGroup appends promtool input for one CPU right-sizing table.
func writeTableGroup(t *testing.T, body *strings.Builder, name string, build func(string, string, string) (sdkdashboard.Builder, error), panel string, pod bool) {
	t.Helper()
	db, err := build(testProject, testDatasource, testClusterLbl)
	require.NoError(t, err)
	queries := panelPromQL(t, db.Dashboard.Spec, panel)
	require.Len(t, queries, 5, name)
	for i := range queries {
		queries[i] = concretePromQL(queries[i], "")
		require.NotContains(t, queries[i], "$", name)
	}

	fmt.Fprintf(body, "  - name: %s\n    interval: 1m\n    input_series:\n", name)
	for _, series := range tableSeries(pod) {
		fmt.Fprintf(body, "      - series: '%s'\n        values: '%s'\n", series.selector, series.values)
	}
	body.WriteString("    promql_expr_test:\n")
	for i, samples := range [][]promSample{
		tableSamples(pod, utilSample),
		tableSamples(pod, usageSample),
		tableSamples(pod, requestSample),
		tableSamples(pod, limitSample),
		tableSamples(pod, recSample),
	} {
		writeEval(body, queries[i], samples)
	}
}

// writeWorkloadLimitGroup appends the workload detail CPU limit query for every limit identity.
func writeWorkloadLimitGroup(t *testing.T, body *strings.Builder) {
	t.Helper()
	db, err := BuildWorkloadDetail(testProject, testDatasource, testClusterLbl)
	require.NoError(t, err)
	expr := concretePromQL(panelPromQL(t, db.Dashboard.Spec, "CPU Limit")[0], "")
	require.NotContains(t, expr, "$")
	fmt.Fprintf(body, "  - name: workload cpu limit\n    interval: 1m\n    input_series:\n")
	var samples []promSample
	for _, id := range []limitIdentity{
		{name: "open", request: 4, want: "+.inf"},
		{name: "zero", request: 0, want: "+.inf"},
		{name: "capped", request: 0, limit: f64(4), want: "4"},
	} {
		writeLimitSeries(body, "acm_rs:workload:cpu_", id, false)
		samples = append(samples, promSample{labels: workloadLimitLabels(id.name), value: id.want})
	}
	body.WriteString("    promql_expr_test:\n")
	writeEval(body, expr, samples)
}

// writePodLimitGroup appends one pod detail CPU limit query. The stat matches a single pod name.
func writePodLimitGroup(t *testing.T, body *strings.Builder, pod, want string) {
	t.Helper()
	db, err := BuildPodDetail(testProject, testDatasource, testClusterLbl)
	require.NoError(t, err)
	expr := concretePromQL(panelPromQL(t, db.Dashboard.Spec, "CPU Limit")[0], pod)
	require.NotContains(t, expr, "$", pod)
	id := limitIdentity{name: pod, want: want}
	switch pod {
	case "open":
		id.request = 4
	case "zero":
		id.request = 0
	case "capped":
		id.request = 0
		id.limit = f64(4)
	default:
		t.Fatalf("unknown pod limit case %s", pod)
	}
	fmt.Fprintf(body, "  - name: pod cpu limit %s\n    interval: 1m\n    input_series:\n", pod)
	writeLimitSeries(body, "acm_rs:pod:cpu_", id, true)
	body.WriteString("    promql_expr_test:\n")
	writeEval(body, expr, []promSample{{labels: podLimitLabels(pod), value: want}})
}

// panelPromQL returns every PromQL expression on a named panel.
func panelPromQL(t *testing.T, spec dashboard.Spec, name string) []string {
	t.Helper()
	p := panelByName(t, spec, name)
	require.NotEmpty(t, p.Spec.Queries, name)
	out := make([]string, 0, len(p.Spec.Queries))
	for _, q := range p.Spec.Queries {
		out = append(out, promQL(t, q.Spec.Plugin.Spec))
	}
	return out
}

// concretePromQL fills dashboard variables so promtool can parse the generated expression.
// pod is the exact pod name for a detail stat; table queries ignore it.
func concretePromQL(expr, pod string) string {
	if pod == "" {
		pod = "unused"
	}
	return strings.NewReplacer(
		"$workload_type", ".*",
		"$memory_profile", "p95",
		"$cpu_profile", "p95",
		"$namespace", "ns",
		"$cluster", "local",
		"$workload", ".*",
		"$pod", pod,
		"$days", "5m",
	).Replace(expr)
}

// tableIdentities returns the rows the filter must keep or drop.
// idle and pending exist only because request is above zero. dead and cap stay hidden.
func tableIdentities() []tableIdentity {
	return []tableIdentity{
		{name: "used", usage: f64(2), request: f64(0), rec: f64(0)},
		{name: "busy", usage: f64(1), request: f64(4), rec: f64(2), limit: f64(8)},
		{name: "idle", usage: f64(0), request: f64(2), rec: f64(0)},
		{name: "pending", request: f64(1)},
		{name: "tiny", usage: f64(0.00413), request: f64(0.004), rec: f64(0.004543)},
		{name: "dead", usage: f64(0), request: f64(0), rec: f64(0), limit: f64(8)},
		{name: "cap", limit: f64(9)},
	}
}

type tableIdentity struct {
	name    string
	usage   *float64
	request *float64
	rec     *float64
	limit   *float64
}

// tableSeries builds the raw samples behind the table identities.
func tableSeries(pod bool) []inputSeries {
	var out []inputSeries
	for _, id := range tableIdentities() {
		prefix := "acm_rs:workload:cpu_"
		if pod {
			prefix = "acm_rs:pod:cpu_"
		}
		for _, metric := range []struct {
			suffix string
			value  *float64
		}{
			{"usage", id.usage},
			{"request", id.request},
			{"recommendation", id.rec},
			{"limit", id.limit},
		} {
			if metric.value == nil {
				continue
			}
			out = append(out, inputSeries{
				selector: fmt.Sprintf("%s%s{%s}", prefix, metric.suffix, inputLabels(id.name, pod)),
				values:   fmt.Sprintf("%g+0x5", *metric.value),
			})
		}
	}
	return out
}

// tableSamples collects the samples a column should keep.
func tableSamples(pod bool, pick func(tableIdentity) (string, bool)) []promSample {
	var out []promSample
	for _, id := range tableIdentities() {
		value, ok := pick(id)
		if !ok {
			continue
		}
		out = append(out, promSample{labels: tableLabels(id.name, pod), value: value})
	}
	return out
}

// utilSample is usage/request when the row is actionable and both series exist.
func utilSample(id tableIdentity) (string, bool) {
	if !actionable(id) || id.usage == nil || id.request == nil {
		return "", false
	}
	if *id.request == 0 {
		return "+.inf", true
	}
	return fmt.Sprintf("%g", *id.usage / *id.request), true
}

// usageSample is the usage value kept for an actionable row.
func usageSample(id tableIdentity) (string, bool) { return shownValue(id.usage, actionable(id)) }

// requestSample is the request value kept for an actionable row.
func requestSample(id tableIdentity) (string, bool) {
	return shownValue(id.request, actionable(id))
}

// limitSample is the limit value kept for an actionable row.
func limitSample(id tableIdentity) (string, bool) { return shownValue(id.limit, actionable(id)) }

// recSample is the recommendation value kept for an actionable row.
func recSample(id tableIdentity) (string, bool) { return shownValue(id.rec, actionable(id)) }

// actionable reports whether usage, request, or recommendation is above zero.
func actionable(id tableIdentity) bool {
	for _, value := range []*float64{id.usage, id.request, id.rec} {
		if value != nil && *value > 0 {
			return true
		}
	}
	return false
}

// shownValue formats a present sample when the row is actionable.
func shownValue(value *float64, keep bool) (string, bool) {
	if value == nil || !keep {
		return "", false
	}
	return fmt.Sprintf("%g", *value), true
}

type limitIdentity struct {
	name    string
	request float64
	limit   *float64
	want    string
}

// writeLimitSeries appends the request series and, when set, the limit series.
func writeLimitSeries(body *strings.Builder, prefix string, id limitIdentity, pod bool) {
	labels := inputLabels(id.name, pod)
	fmt.Fprintf(body, "      - series: '%srequest{%s}'\n        values: '%g+0x5'\n", prefix, labels, id.request)
	if id.limit != nil {
		fmt.Fprintf(body, "      - series: '%slimit{%s}'\n        values: '%g+0x5'\n", prefix, labels, *id.limit)
	}
}

// inputLabels are the raw series labels promtool loads.
func inputLabels(name string, pod bool) string {
	if pod {
		return fmt.Sprintf(`cluster="local",namespace="ns",pod="%s",profile="p95",workload="%s",workload_type="Deployment"`, name, name)
	}
	return fmt.Sprintf(`cluster="local",namespace="ns",profile="p95",workload="%s",workload_type="Deployment"`, name)
}

// tableLabels are the labels left after max by on a table query.
func tableLabels(name string, pod bool) string {
	if pod {
		return fmt.Sprintf(`{namespace="ns",pod="%s",workload="%s",workload_type="Deployment"}`, name, name)
	}
	return fmt.Sprintf(`{namespace="ns",workload="%s",workload_type="Deployment"}`, name)
}

// workloadLimitLabels are the labels left after max by on the workload limit stat.
func workloadLimitLabels(name string) string {
	return fmt.Sprintf(`{cluster="local",namespace="ns",profile="p95",workload="%s",workload_type="Deployment"}`, name)
}

// podLimitLabels are the labels left after max by on the pod limit stat.
func podLimitLabels(name string) string {
	return fmt.Sprintf(`{cluster="local",namespace="ns",pod="%s",profile="p95",workload="%s",workload_type="Deployment"}`, name, name)
}

// f64 returns a pointer to v for optional series values.
func f64(v float64) *float64 { return &v }

// writeEval appends one promql_expr_test entry.
func writeEval(body *strings.Builder, expr string, samples []promSample) {
	quoted, err := json.Marshal(expr)
	if err != nil {
		panic(err) // a string always marshals
	}
	fmt.Fprintf(body, "      - expr: %s\n        eval_time: 5m\n        exp_samples:\n", quoted)
	for _, sample := range samples {
		fmt.Fprintf(body, "          - labels: '%s'\n            value: %s\n", sample.labels, sample.value)
	}
}

// runPromtool evaluates a generated rules file with the pinned promtool binary.
func runPromtool(t *testing.T, yamlBody string) {
	t.Helper()
	promtool := os.Getenv("PROMTOOL")
	if promtool == "" {
		promtool = "promtool"
	}
	tool, err := exec.LookPath(promtool)
	require.NoError(t, err, "promtool is required; run make test-promql to install the pinned version")
	testFile := filepath.Join(t.TempDir(), "rules.yaml")
	require.NoError(t, os.WriteFile(testFile, []byte(yamlBody), 0o600))
	cmd := exec.CommandContext(t.Context(), tool, "test", "rules", testFile)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "promtool evaluation failed:\n%s\n%s", output, yamlBody)
}
