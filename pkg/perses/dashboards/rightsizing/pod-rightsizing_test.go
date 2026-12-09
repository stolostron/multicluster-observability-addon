// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rightsizing

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// promQL returns the Prometheus expression stored on a query plugin spec.
func promQL(t *testing.T, pluginSpec any) string {
	t.Helper()
	raw, err := json.Marshal(pluginSpec)
	require.NoError(t, err)
	var spec struct {
		Query string `json:"query"`
	}
	require.NoError(t, json.Unmarshal(raw, &spec))
	return spec.Query
}

// TestBuildPodRightSizing verifies the pod overview dashboard queries and drill-down link.
func TestBuildPodRightSizing(t *testing.T) {
	db, err := BuildPodRightSizing(testProject, testDatasource, testClusterLbl)
	require.NoError(t, err)
	assert.Equal(t, "acm-rs-pod-overview", db.Dashboard.Metadata.Name)
	raw, err := json.Marshal(db.Dashboard.Spec)
	require.NoError(t, err)
	specStr := string(raw)
	assert.Contains(t, specStr, "acm_rs:pod:cpu_usage")
	assert.Contains(t, specStr, "acm_rs:pod:memory_usage")
	assert.Contains(t, specStr, "acm-rs-pod-detail")
	assert.NotContains(t, specStr, "acm_rs:workload:cpu_usage")
	assert.NotContains(t, specStr, `"text":"N/A"`, "missing pod fields must stay blank")
}

// TestPodOverviewTablesOmitRowsWithNothingToActOn checks pod tables drop inventory-only and all-zero rows.
func TestPodOverviewTablesOmitRowsWithNothingToActOn(t *testing.T) {
	db, err := BuildPodRightSizing(testProject, testDatasource, testClusterLbl)
	require.NoError(t, err)
	require.Len(t, db.Dashboard.Spec.Panels, 2, "pod overview retains both resource tables")
	for name, p := range db.Dashboard.Spec.Panels {
		require.Equal(t, "Table", p.Spec.Plugin.Kind)
		t.Run(name, func(t *testing.T) {
			require.Len(t, p.Spec.Queries, 5)
			raw, err := json.Marshal(p.Spec)
			require.NoError(t, err)
			spec := string(raw)
			assert.NotContains(t, spec, "acm_rs:pod:info")
			assert.Contains(t, promQL(t, p.Spec.Queries[1].Spec.Plugin.Spec), "> 0")
			assert.NotContains(t, spec, `"name":"value #6"`)
			assert.NotContains(t, spec, `"text":"N/A"`)
		})
	}
}

// TestBuildPodDetail verifies the pod detail dashboard layout, variables, and panels.
func TestBuildPodDetail(t *testing.T) {
	db, err := BuildPodDetail(testProject, testDatasource, testClusterLbl)
	require.NoError(t, err)
	assert.Equal(t, "acm-rs-pod-detail", db.Dashboard.Metadata.Name)
	assert.Len(t, db.Dashboard.Spec.Layouts, 3, "back link, CPU group, Memory group")
	assert.Len(t, db.Dashboard.Spec.Panels, 13, "back link, ten stats, and two time-series charts")
	for name, p := range db.Dashboard.Spec.Panels {
		assert.NotEqual(t, "Table", p.Spec.Plugin.Kind, "pod detail panel %s must not be a table", name)
	}
	varNames := extractVarNames(db.Dashboard.Spec.Variables)
	assert.Contains(t, varNames, "cluster")
	assert.Contains(t, varNames, "namespace")
	assert.Contains(t, varNames, "pod")
	assert.NotContains(t, varNames, "workload", "pod detail should not expose unused workload variable")
	assert.NotContains(t, varNames, "workload_type", "pod detail should not expose unused workload_type variable")
	raw, err := json.Marshal(db.Dashboard.Spec)
	require.NoError(t, err)
	specStr := string(raw)
	assert.Contains(t, specStr, "acm_rs:pod:cpu_recommendation")
	assert.Contains(t, specStr, "acm_rs:pod:memory_recommendation")
	assert.Contains(t, specStr, "CPU Over Time - Pod")
	assert.Contains(t, specStr, "Memory Over Time - Pod")
	assert.Contains(t, specStr, "+Inf", "an unset pod limit must still return a sample")
	assert.Contains(t, specStr, "No limit")
	assert.NotContains(t, specStr, "acm_rs:workload:cpu_usage")
}
