package acm

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/perses/perses/go-sdk/dashboard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dashboardBuilder func(project, datasource, clusterLabel string) (dashboard.Builder, error)

var metricsInspectorDashboards = map[string]dashboardBuilder{
	"acm-metrics-cardinality-overview": BuildACMMetricsCardinalityOverview,
	"acm-metrics-cardinality-cluster":  BuildACMMetricsCardinalityCluster,
	"acm-metrics-cardinality-name":     BuildACMMetricsCardinalityName,
	"acm-thanos-bucket":                BuildACMThanosBucket,
}

type renderedTransform struct {
	Kind string `json:"kind"`
}

// renderedDashboard is the subset of the rendered dashboard JSON these tests
// inspect.
type renderedDashboard struct {
	Spec struct {
		Variables []struct {
			Spec struct {
				Name   string `json:"name"`
				Plugin struct {
					Spec struct {
						LabelName string   `json:"labelName"`
						Matchers  []string `json:"matchers"`
					} `json:"spec"`
				} `json:"plugin"`
			} `json:"spec"`
		} `json:"variables"`
		Panels map[string]struct {
			Spec struct {
				Display struct {
					Name string `json:"name"`
				} `json:"display"`
				Plugin struct {
					Kind string `json:"kind"`
					Spec struct {
						ColumnSettings []struct {
							Name     string `json:"name"`
							DataLink *struct {
								URL string `json:"url"`
							} `json:"dataLink"`
						} `json:"columnSettings"`
						Transforms []renderedTransform `json:"transforms"`
						YAxis      *struct {
							Min *float64 `json:"min"`
						} `json:"yAxis"`
					} `json:"spec"`
				} `json:"plugin"`
				Queries []struct {
					Spec struct {
						Plugin struct {
							Spec struct {
								Query string `json:"query"`
							} `json:"spec"`
						} `json:"plugin"`
					} `json:"spec"`
				} `json:"queries"`
			} `json:"spec"`
		} `json:"panels"`
	} `json:"spec"`
}

func renderDashboard(t *testing.T, build dashboardBuilder) renderedDashboard {
	t.Helper()
	b, err := build("test-project", "test-datasource", "")
	require.NoError(t, err)
	raw, err := json.Marshal(b.Dashboard)
	require.NoError(t, err)
	var d renderedDashboard
	require.NoError(t, json.Unmarshal(raw, &d))
	return d
}

func (d renderedDashboard) variableNames() []string {
	names := make([]string, 0, len(d.Spec.Variables))
	for _, v := range d.Spec.Variables {
		names = append(names, v.Spec.Name)
	}
	return names
}

func TestMetricsInspectorDashboardsBuild(t *testing.T) {
	for name, build := range metricsInspectorDashboards {
		t.Run(name, func(t *testing.T) {
			b, err := build("test-project", "test-datasource", "")
			require.NoError(t, err)
			assert.Equal(t, name, b.Dashboard.Metadata.Name)
			assert.Equal(t, "test-project", b.Dashboard.Metadata.Project)
			assert.NotEmpty(t, b.Dashboard.Spec.Panels)
		})
	}
}

func TestMetricsInspectorDashboardsDoNotUseLegacyRecordingRules(t *testing.T) {
	for name, build := range metricsInspectorDashboards {
		t.Run(name, func(t *testing.T) {
			d := renderDashboard(t, build)
			for _, v := range d.Spec.Variables {
				for _, m := range v.Spec.Plugin.Spec.Matchers {
					assert.NotContains(t, m, ":cardinality", "variable %q", v.Spec.Name)
				}
			}
			for _, p := range d.Spec.Panels {
				for _, q := range p.Spec.Queries {
					assert.NotContains(t, q.Spec.Plugin.Spec.Query, ":cardinality", "panel %q", p.Spec.Display.Name)
				}
			}
		})
	}
}

var variableRef = regexp.MustCompile(`\$([a-z_]+)`)

// Every $variable used by a query or a variable matcher must be defined by
// the dashboard, otherwise the query silently returns nothing.
func TestMetricsInspectorDashboardsReferenceDefinedVariables(t *testing.T) {
	for name, build := range metricsInspectorDashboards {
		t.Run(name, func(t *testing.T) {
			d := renderDashboard(t, build)
			defined := d.variableNames()
			check := func(where, expr string) {
				for _, m := range variableRef.FindAllStringSubmatch(expr, -1) {
					// "$1" in label_replace is not a variable and is not matched by the regexp.
					assert.Contains(t, defined, m[1], "%s references undefined variable $%s: %s", where, m[1], expr)
				}
			}
			for _, v := range d.Spec.Variables {
				for _, m := range v.Spec.Plugin.Spec.Matchers {
					check(fmt.Sprintf("variable %q", v.Spec.Name), m)
				}
			}
			for _, p := range d.Spec.Panels {
				for _, q := range p.Spec.Queries {
					check(fmt.Sprintf("panel %q", p.Spec.Display.Name), q.Spec.Plugin.Spec.Query)
				}
			}
		})
	}
}

// Merged tables name their value columns "value #<query index>". A column
// setting that points to a missing query index is silently ignored by Perses,
// so the columns must match the queries one to one.
func TestMetricsInspectorMergedTablesMatchTheirQueries(t *testing.T) {
	for name, build := range metricsInspectorDashboards {
		t.Run(name, func(t *testing.T) {
			d := renderDashboard(t, build)
			for _, p := range d.Spec.Panels {
				if p.Spec.Plugin.Kind != "Table" {
					continue
				}
				merged := slices.ContainsFunc(p.Spec.Plugin.Spec.Transforms, func(tr renderedTransform) bool {
					return tr.Kind == "MergeSeries"
				})
				if !merged {
					continue
				}
				var valueColumns []string
				for _, c := range p.Spec.Plugin.Spec.ColumnSettings {
					if strings.HasPrefix(c.Name, "value #") {
						valueColumns = append(valueColumns, c.Name)
					}
				}
				expected := make([]string, 0, len(p.Spec.Queries))
				for i := range p.Spec.Queries {
					expected = append(expected, fmt.Sprintf("value #%d", i+1))
				}
				assert.ElementsMatch(t, expected, valueColumns, "panel %q", p.Spec.Display.Name)
			}
		})
	}
}

// Every time series panel plots non-negative values and must start its y-axis
// at 0 like the original Grafana panels. Without an explicit min, Perses starts
// the axis slightly below the lowest value and exaggerates small variations.
func TestMetricsInspectorTimeSeriesStartAtZero(t *testing.T) {
	for name, build := range metricsInspectorDashboards {
		t.Run(name, func(t *testing.T) {
			d := renderDashboard(t, build)
			charts := 0
			for _, p := range d.Spec.Panels {
				if p.Spec.Plugin.Kind != "TimeSeriesChart" {
					continue
				}
				charts++
				yAxis := p.Spec.Plugin.Spec.YAxis
				require.NotNil(t, yAxis, "panel %q has no yAxis", p.Spec.Display.Name)
				require.NotNil(t, yAxis.Min, "panel %q has no yAxis min", p.Spec.Display.Name)
				assert.Zero(t, *yAxis.Min, "panel %q", p.Spec.Display.Name)
			}
			assert.Positive(t, charts)
		})
	}
}

// Drill-down links must target a metrics inspector dashboard and only set
// variables that the target dashboard defines.
func TestMetricsInspectorDrillDownLinks(t *testing.T) {
	variablesByDashboard := map[string][]string{}
	for name, build := range metricsInspectorDashboards {
		variablesByDashboard[name] = renderDashboard(t, build).variableNames()
	}

	links := 0
	for name, build := range metricsInspectorDashboards {
		d := renderDashboard(t, build)
		for _, p := range d.Spec.Panels {
			for _, c := range p.Spec.Plugin.Spec.ColumnSettings {
				if c.DataLink == nil {
					continue
				}
				links++
				u, err := url.Parse(c.DataLink.URL)
				require.NoError(t, err)
				target := u.Query().Get("dashboard")
				targetVars, ok := variablesByDashboard[target]
				require.True(t, ok, "%s panel %q links to unknown dashboard %q", name, p.Spec.Display.Name, target)
				for param := range u.Query() {
					if v, ok := strings.CutPrefix(param, "var-"); ok {
						assert.Contains(t, targetVars, v, "%s panel %q sets undefined variable %q on %s", name, p.Spec.Display.Name, v, target)
					}
				}
			}
		}
	}
	assert.Positive(t, links)
}

func TestMetricsInspectorDashboardVariables(t *testing.T) {
	tests := []struct {
		dashboard string
		variable  string
		labelName string
		matcher   string
	}{
		{"acm-metrics-cardinality-cluster", "cluster", "by_cluster", `cardinality_estimate{group_by_keys="cluster"}`},
		{"acm-metrics-cardinality-name", "metric_name", "by__name__", `cardinality_estimate{group_by_keys="__name__"}`},
		{"acm-metrics-cardinality-name", "cluster", "cluster", `{__name__="$metric_name"}`},
		{"acm-metrics-cardinality-name", "namespace", "namespace", `{__name__="$metric_name",cluster="$cluster"}`},
	}

	for _, tc := range tests {
		t.Run(tc.dashboard+"/"+tc.variable, func(t *testing.T) {
			d := renderDashboard(t, metricsInspectorDashboards[tc.dashboard])
			idx := slices.Index(d.variableNames(), tc.variable)
			require.NotEqual(t, -1, idx, "variable %q not found", tc.variable)
			v := d.Spec.Variables[idx].Spec.Plugin.Spec
			assert.Equal(t, tc.labelName, v.LabelName)
			assert.Equal(t, []string{tc.matcher}, v.Matchers)
		})
	}
}
