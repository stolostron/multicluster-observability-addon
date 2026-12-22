//go:build promql

package virtualization

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPVCSizingWithPromtool(t *testing.T) {
	const key = `{cluster="east",namespace="prod",persistentvolumeclaim="disk",storageclass="ssd",uid="id"}`
	const nameKey = `{cluster="east",namespace="prod",persistentvolumeclaim="disk"}`
	var fixture strings.Builder
	fixture.WriteString("tests:\n- input_series:\n")
	for series, value := range map[string]int{
		PVCOriginalMetric + key:                                                100,
		"kubevirt_cdi_pvc_filesystem_overhead_bytes" + key:                     10,
		"kubevirt_cdi_pvc_allocated_size_bytes" + key:                          250,
		"kube_persistentvolumeclaim_resource_requests_storage_bytes" + nameKey: 200,
		`kubevirt_cdi_storageprofile_info{cluster="east",storageclass="ssd",provisioner="driver",minsupportedsizecomparison="below"}`: 1,
		// Same name in another cluster, with no storage profile or VM, and
		// two VM references to the east claim. Neither changes the totals.
		`kubevirt_vm_disk_allocated_size_bytes{cluster="east",namespace="prod",persistentvolumeclaim="disk",name="a"}`: 250,
		`kubevirt_vm_disk_allocated_size_bytes{cluster="east",namespace="prod",persistentvolumeclaim="disk",name="b"}`: 250,
		PVCOriginalMetric + strings.Replace(key, "east", "west", 1):                                                    300,
		"kubevirt_cdi_pvc_filesystem_overhead_bytes" + strings.Replace(key, "east", "west", 1):                         0,
		"kubevirt_cdi_pvc_allocated_size_bytes" + strings.Replace(key, "east", "west", 1):                              350,
		"kube_persistentvolumeclaim_resource_requests_storage_bytes" + strings.Replace(nameKey, "east", "west", 1):     300,
		PVCOriginalMetric + strings.Replace(key, "disk", "pending", 1):                                                 1000,
	} {
		fmt.Fprintf(&fixture, "  - series: '%s'\n    values: '%d'\n", series, value)
	}
	fixture.WriteString("  promql_expr_test:\n")
	render := strings.NewReplacer("$cluster", ".*", "$namespace", ".*", "$storageclass", ".*", "$persistentvolumeclaim", ".*")
	for _, check := range []struct {
		expr string
		want int
	}{
		{pvcSumRequested, 400},
		{pvcSumAllocated, 600},
		{pvcSumExtra, 200},
		{pvcSumPercent, 50},
		{"sum(" + pvcMinOrResize + pvcRows + ")", 90},
		{"sum(" + pvcVendor + pvcRows + ")", 100},
		{"sum(" + pvcOverhead + pvcRows + ")", 10},
		{"sum(" + pvcDetails + ")", 200},
		{"sum(" + pvcClassSummary + ")", 200},
		{`sum((` + pvcDetails + `) and on(minsupportedsizecomparison) label_replace(vector(1), "minsupportedsizecomparison", "below", "", ""))`, 150},
		{"count(" + pvcVMs + ")", 2},
	} {
		fmt.Fprintf(&fixture, "  - expr: '%s'\n    exp_samples:\n    - labels: '{}'\n      value: %d\n", render.Replace(check.expr), check.want)
	}
	fmt.Fprintf(&fixture, "  - expr: '%s'\n    exp_samples: []\n", render.Replace(strings.ReplaceAll(pvcSumExtra, "$cluster", "legacy")))
	file := filepath.Join(t.TempDir(), "pvc-sizing.yaml")
	require.NoError(t, os.WriteFile(file, []byte(fixture.String()), 0o600))
	tool := os.Getenv("PROMTOOL")
	if tool == "" {
		tool = "promtool"
	}
	output, err := exec.CommandContext(t.Context(), tool, "test", "rules", file).CombinedOutput()
	require.NoError(t, err, "%s", output)
}
