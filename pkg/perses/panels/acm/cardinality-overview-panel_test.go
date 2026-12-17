package acm

import (
	"encoding/json"
	"testing"

	"github.com/perses/perses/go-sdk/panel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func renderPluginSpec(t *testing.T, opt panel.Option) map[string]any {
	t.Helper()
	b, err := panel.New("test", opt)
	require.NoError(t, err)
	assert.Equal(t, "TimeSeriesChart", b.Spec.Plugin.Kind)
	raw, err := json.Marshal(b.Spec.Plugin.Spec)
	require.NoError(t, err)
	var spec map[string]any
	require.NoError(t, json.Unmarshal(raw, &spec))
	return spec
}

func TestTimeSeriesChartFromZero(t *testing.T) {
	tests := []struct {
		name      string
		opt       panel.Option
		wantYAxis map[string]any
	}{
		{
			name:      "without y-axis options",
			opt:       timeSeriesChartFromZero(listLegend()),
			wantYAxis: map[string]any{"min": float64(0)},
		},
		{
			name: "cardinality keeps its format",
			opt:  cardinalityTimeSeriesOptions(),
			wantYAxis: map[string]any{
				"min":    float64(0),
				"format": map[string]any{"unit": "decimal", "shortValues": true},
			},
		},
		{
			name: "churn keeps its format and max",
			opt:  churnTimeSeriesOptions(),
			wantYAxis: map[string]any{
				"min":    float64(0),
				"max":    float64(1),
				"format": map[string]any{"unit": "percent-decimal", "decimalPlaces": float64(2)},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec := renderPluginSpec(t, tc.opt)
			assert.Equal(t, tc.wantYAxis, spec["yAxis"])
		})
	}
}

func TestTimeSeriesExtraOptionsOverrideDefaults(t *testing.T) {
	spec := renderPluginSpec(t, churnTimeSeriesOptions(
		tableLegend("last-number", "max"),
		fixedColors("#F2495C", "#5794F2"),
	))

	assert.Equal(t, map[string]any{
		"position": "bottom",
		"mode":     "table",
		"values":   []any{"last-number", "max"},
	}, spec["legend"])
	assert.Equal(t, []any{
		map[string]any{"queryIndex": float64(0), "colorMode": "fixed", "colorValue": "#F2495C"},
		map[string]any{"queryIndex": float64(1), "colorMode": "fixed", "colorValue": "#5794F2"},
	}, spec["querySettings"])
}
