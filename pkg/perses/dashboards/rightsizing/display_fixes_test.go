// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package rightsizing

import (
	"testing"

	sdkdashboard "github.com/perses/perses/go-sdk/dashboard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
