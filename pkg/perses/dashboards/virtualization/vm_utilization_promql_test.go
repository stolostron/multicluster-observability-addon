//go:build promql

package virtualization

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Run with make test-promql to evaluate the dashboard's generated queries
// without importing Prometheus's TSDB test dependencies.
func TestVMUtilizationWithPromtool(t *testing.T) {
	tool := os.Getenv("PROMTOOL")
	if tool == "" {
		tool = "promtool"
	}
	tool, err := exec.LookPath(tool)
	require.NoError(t, err, "promtool is required; run make test-promql")

	builder, err := BuildVMUtilization("test-project", "test-datasource")
	require.NoError(t, err)
	queries := panelPromQL(t, builder.Dashboard.Spec, "Virtual Machines Utilization")
	require.GreaterOrEqual(t, len(queries), 14)

	for _, tc := range []struct {
		name  string
		query int
		at10m float64
		at21m float64
	}{
		{"cpu fraction", 3, 0.25, 0.25},
		{"memory fraction", 6, 0.5, 0.5},
		{"io wait seconds per second", 12, 0.1, 0.1},
		{"swap bytes per second", 13, 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expression := strings.NewReplacer(
				"$cluster", "cluster-a", "$namespace", "vm-ns",
				"$name", "long-running", "$status", "running",
			).Replace(queries[tc.query])
			fixture := fmt.Sprintf(`evaluation_interval: 1m
tests:
- interval: 1m
  input_series:
  - series: 'kubevirt_vm_info{cluster="cluster-a",namespace="vm-ns",name="long-running",status_group="running"}'
    values: '1+0x21'
  - series: 'kubevirt_vmi_cpu_usage_seconds_total{cluster="cluster-a",namespace="vm-ns",name="long-running"}'
    values: '1000000000+30x21'
  - series: 'kubevirt_vm_resource_requests{cluster="cluster-a",namespace="vm-ns",name="long-running",resource="cpu",unit="cores",source="guest_effective"}'
    values: '2+0x21'
  - series: 'kubevirt_vmi_memory_used_bytes{cluster="cluster-a",namespace="vm-ns",name="long-running"}'
    values: '1073741824+0x21'
  - series: 'kubevirt_vm_resource_requests{cluster="cluster-a",namespace="vm-ns",name="long-running",resource="memory",unit="bytes",source="guest_effective"}'
    values: '2147483648+0x21'
  - series: 'kubevirt_vmi_vcpu_wait_seconds_total{cluster="cluster-a",namespace="vm-ns",name="long-running"}'
    values: '1000000000+6x21'
  - series: 'kubevirt_vmi_memory_swap_in_traffic_bytes{cluster="cluster-a",namespace="vm-ns",name="long-running"}'
    values: '30000000000+60x10 30000000600+0x10'
  - series: 'kubevirt_vmi_memory_swap_out_traffic_bytes{cluster="cluster-a",namespace="vm-ns",name="long-running"}'
    values: '30000000000+120x10 30000001200+0x10'
  promql_expr_test:
  - expr: %s
    eval_time: 10m
    exp_samples:
    - labels: '{cluster="cluster-a",namespace="vm-ns",name="long-running"}'
      value: %g
  - expr: %s
    eval_time: 21m
    exp_samples:
    - labels: '{cluster="cluster-a",namespace="vm-ns",name="long-running"}'
      value: %g
  - expr: %s
    eval_time: 21m
    exp_samples: []
`, strconv.Quote(expression), tc.at10m, strconv.Quote(expression), tc.at21m,
				strconv.Quote(strings.ReplaceAll(expression, `status_group=~"running"`, `status_group=~"non_running"`)))
			path := filepath.Join(t.TempDir(), "utilization.yaml")
			require.NoError(t, os.WriteFile(path, []byte(fixture), 0o600))
			cmd := exec.CommandContext(t.Context(), tool, "test", "rules", path)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "promtool evaluation failed:\n%s", output)
		})
	}
}
