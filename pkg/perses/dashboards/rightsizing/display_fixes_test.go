// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rightsizing

import (
	"encoding/json"
	"testing"

	sdkdashboard "github.com/perses/perses/go-sdk/dashboard"
	dashboard "github.com/perses/spec/go/dashboard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// panelByName returns the dashboard panel with the given display name.
func panelByName(t *testing.T, spec dashboard.Spec, name string) *dashboard.Panel {
	t.Helper()
	for _, candidate := range spec.Panels {
		if candidate.Spec.Display != nil && candidate.Spec.Display.Name == name {
			return candidate
		}
	}
	require.Fail(t, "panel not found", name)
	return nil
}

// TestResourceTablesOmitRowsWithNothingToActOn checks workload and pod tables
// keep a row only when usage, request, or recommendation is above zero.
func TestResourceTablesOmitRowsWithNothingToActOn(t *testing.T) {
	builders := []struct {
		name  string
		build func(string, string, string) (sdkdashboard.Builder, error)
	}{
		{"workload overview", BuildWorkloadRightSizing},
		{"pod overview", BuildPodRightSizing},
		{"workload detail", BuildWorkloadDetail},
	}
	for _, b := range builders {
		t.Run(b.name, func(t *testing.T) {
			db, err := b.build(testProject, testDatasource, testClusterLbl)
			require.NoError(t, err)
			tables := 0
			for _, p := range db.Dashboard.Spec.Panels {
				if p.Spec.Plugin.Kind != "Table" {
					continue
				}
				tables++
				require.Len(t, p.Spec.Queries, 5)
				for i, q := range p.Spec.Queries {
					expr := promQL(t, q.Spec.Plugin.Spec)
					assert.Contains(t, expr, "> 0", "query %d must drop an all-zero identity", i)
					assert.NotContains(t, expr, "+Inf", "query %d must not invent an unlimited table cell", i)
					assert.NotContains(t, expr, "acm_rs:pod:info", "query %d must not create an inventory-only row", i)
					assert.NotContains(t, expr, "@ end()")
				}
				assert.Contains(t, promQL(t, p.Spec.Queries[0].Spec.Plugin.Spec), "and on (")
				assert.Contains(t, promQL(t, p.Spec.Queries[3].Spec.Plugin.Spec), "and on (")
			}
			assert.Positive(t, tables)
		})
	}
}

// TestUnsetLimitStatsSayNoLimit checks a missing limit with a request renders as text.
// clamp_min keeps a recorded request of zero from becoming NaN before * +Inf.
func TestUnsetLimitStatsSayNoLimit(t *testing.T) {
	for _, build := range []func(string, string, string) (sdkdashboard.Builder, error){
		BuildWorkloadDetail, BuildPodDetail,
	} {
		db, err := build(testProject, testDatasource, testClusterLbl)
		require.NoError(t, err)
		t.Run(db.Dashboard.Metadata.Name, func(t *testing.T) {
			found := 0
			for _, name := range []string{"CPU Limit", "Memory Limit"} {
				p := panelByName(t, db.Dashboard.Spec, name)
				require.Equal(t, "StatChart", p.Spec.Plugin.Kind)
				expr := promQL(t, p.Spec.Queries[0].Spec.Plugin.Spec)
				assert.Contains(t, expr, "clamp_min(")
				assert.Contains(t, expr, "* +Inf")
				raw, err := json.Marshal(p.Spec.Plugin.Spec)
				require.NoError(t, err)
				var spec struct {
					Mappings []struct {
						Kind string `json:"kind"`
						Spec struct {
							Value  string `json:"value"`
							Result struct {
								Value string `json:"value"`
							} `json:"result"`
						} `json:"spec"`
					} `json:"mappings"`
				}
				require.NoError(t, json.Unmarshal(raw, &spec))
				require.Len(t, spec.Mappings, 1)
				assert.Equal(t, "Value", spec.Mappings[0].Kind)
				assert.Equal(t, "Infinity", spec.Mappings[0].Spec.Value)
				assert.Equal(t, "No limit", spec.Mappings[0].Spec.Result.Value)
				found++
			}
			assert.Equal(t, 2, found)
		})
	}

	overview, err := BuildWorkloadRightSizing(testProject, testDatasource, testClusterLbl)
	require.NoError(t, err)
	raw, err := json.Marshal(overview.Dashboard.Spec)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "+Inf", "an overview sum must not become unlimited because one workload has no limit")
}

// TestCPUCoreDisplayKeepsSmallValues checks CPU cores omit decimalPlaces so Perses uses auto precision.
func TestCPUCoreDisplayKeepsSmallValues(t *testing.T) {
	type built = func(string, string, string) (sdkdashboard.Builder, error)
	two := 2
	for _, tc := range []struct {
		name   string
		build  built
		panel  string
		places *int
	}{
		{"workload cpu table", BuildWorkloadRightSizing, "Workload CPU Table", nil},
		{"workload memory table", BuildWorkloadRightSizing, "Workload Memory Table", &two},
		{"pod cpu table", BuildPodRightSizing, "Pod CPU Table", nil},
		{"pod memory table", BuildPodRightSizing, "Pod Memory Table", &two},
		{"detail pod cpu table", BuildWorkloadDetail, "Pod CPU Table", nil},
		{"detail pod memory table", BuildWorkloadDetail, "Pod Memory Table", &two},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := tc.build(testProject, testDatasource, testClusterLbl)
			require.NoError(t, err)
			p := panelByName(t, db.Dashboard.Spec, tc.panel)
			raw, err := json.Marshal(p.Spec.Plugin.Spec)
			require.NoError(t, err)
			var spec struct {
				ColumnSettings []struct {
					Name   string `json:"name"`
					Format *struct {
						Unit          string `json:"unit"`
						DecimalPlaces *int   `json:"decimalPlaces"`
					} `json:"format"`
				} `json:"columnSettings"`
			}
			require.NoError(t, json.Unmarshal(raw, &spec))
			for _, col := range spec.ColumnSettings {
				if col.Format == nil {
					continue
				}
				if col.Name == "value #1" {
					require.NotNil(t, col.Format.DecimalPlaces, "utilization stays a percent")
					assert.Equal(t, 2, *col.Format.DecimalPlaces, "utilization stays a percent")
					assert.Equal(t, "percent-decimal", col.Format.Unit)
					continue
				}
				if tc.places == nil {
					assert.Nil(t, col.Format.DecimalPlaces, "%s uses Perses auto precision", col.Name)
					assert.Equal(t, "decimal", col.Format.Unit, col.Name)
					continue
				}
				require.NotNil(t, col.Format.DecimalPlaces, col.Name)
				assert.Equal(t, *tc.places, *col.Format.DecimalPlaces, col.Name)
			}
		})
	}

	overview, err := BuildWorkloadRightSizing(testProject, testDatasource, testClusterLbl)
	require.NoError(t, err)
	for _, name := range []string{"CPU Recommendation", "CPU Usage", "CPU Request", "CPU Limit"} {
		got := statDecimalPlaces(t, overview.Dashboard.Spec, name)
		require.NotNil(t, got, name)
		assert.Equal(t, 2, *got, name)
	}

	for _, tc := range []struct {
		build built
		stat  string
	}{
		{BuildWorkloadDetail, "CPU Recommendation"},
		{BuildWorkloadDetail, "CPU Usage"},
		{BuildWorkloadDetail, "CPU Request"},
		{BuildWorkloadDetail, "CPU Limit"},
		{BuildPodDetail, "CPU Recommendation"},
		{BuildPodDetail, "CPU Usage"},
		{BuildPodDetail, "CPU Request"},
		{BuildPodDetail, "CPU Limit"},
	} {
		db, err := tc.build(testProject, testDatasource, testClusterLbl)
		require.NoError(t, err)
		assert.Nil(t, statDecimalPlaces(t, db.Dashboard.Spec, tc.stat), "%s uses Perses auto precision", tc.stat)
	}

	for _, tc := range []struct {
		build  built
		panel  string
		places *int
	}{
		{BuildWorkloadDetail, "CPU Over Time - Workload", nil},
		{BuildWorkloadDetail, "Memory Over Time - Workload", &two},
		{BuildPodDetail, "CPU Over Time - Pod", nil},
		{BuildPodDetail, "Memory Over Time - Pod", &two},
	} {
		db, err := tc.build(testProject, testDatasource, testClusterLbl)
		require.NoError(t, err)
		p := panelByName(t, db.Dashboard.Spec, tc.panel)
		raw, err := json.Marshal(p.Spec.Plugin.Spec)
		require.NoError(t, err)
		var spec struct {
			YAxis struct {
				Format struct {
					DecimalPlaces *int `json:"decimalPlaces"`
				} `json:"format"`
			} `json:"yAxis"`
		}
		require.NoError(t, json.Unmarshal(raw, &spec))
		if tc.places == nil {
			assert.Nil(t, spec.YAxis.Format.DecimalPlaces, "%s uses Perses auto precision", tc.panel)
			continue
		}
		require.NotNil(t, spec.YAxis.Format.DecimalPlaces, tc.panel)
		assert.Equal(t, *tc.places, *spec.YAxis.Format.DecimalPlaces, tc.panel)
	}
}

// statDecimalPlaces returns the StatChart decimalPlaces, or nil when the field is omitted.
func statDecimalPlaces(t *testing.T, spec dashboard.Spec, name string) *int {
	t.Helper()
	p := panelByName(t, spec, name)
	require.Equal(t, "StatChart", p.Spec.Plugin.Kind)
	raw, err := json.Marshal(p.Spec.Plugin.Spec)
	require.NoError(t, err)
	var plugin struct {
		Format struct {
			DecimalPlaces *int `json:"decimalPlaces"`
		} `json:"format"`
	}
	require.NoError(t, json.Unmarshal(raw, &plugin))
	return plugin.Format.DecimalPlaces
}
