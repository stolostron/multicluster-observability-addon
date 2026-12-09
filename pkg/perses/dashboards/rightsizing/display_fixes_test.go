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
