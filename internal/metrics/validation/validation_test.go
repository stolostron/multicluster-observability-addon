// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package validation

import (
	"testing"

	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/rulefmt"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	sigYaml "sigs.k8s.io/yaml"
)

func TestResultMethods(t *testing.T) {
	// Valid result
	validRes := Result{}
	assert.True(t, validRes.Valid())
	assert.Equal(t, "AllConfigurationsValid", validRes.Reason())
	assert.Equal(t, "Configuration is valid", validRes.Message(100))

	// Invalid result with truncation
	issues := []Issue{
		{FieldPath: "spec.scrapeInterval", Reason: "InvalidDuration", Message: "cannot parse duration"},
		{FieldPath: "spec.scrapeTimeout", Reason: "TimeoutExceedsInterval", Message: "timeout greater than interval"},
		{FieldPath: "spec.staticConfigs[0].targets[0]", Reason: "InvalidTarget", Message: "invalid target"},
	}
	res := newResult(issues)
	assert.False(t, res.Valid())
	assert.Equal(t, "InvalidDuration", res.Reason())

	fullMsg := res.Message(0)
	assert.Contains(t, fullMsg, "spec.scrapeInterval")
	assert.Contains(t, fullMsg, "spec.scrapeTimeout")
	assert.Contains(t, fullMsg, "spec.staticConfigs[0].targets[0]")

	// Truncate to short length
	shortMsg := res.Message(40)
	assert.Contains(t, shortMsg, "(+")
}

func TestValidateScrapeConfigSpec(t *testing.T) {
	tests := []struct {
		name           string
		spec           *cooprometheusv1alpha1.ScrapeConfigSpec
		expectedIssues []struct {
			fieldPath string
			reason    string
		}
	}{
		{
			name: "valid scrape config",
			spec: &cooprometheusv1alpha1.ScrapeConfigSpec{
				ScrapeInterval: ptr.To(cooprometheusv1.Duration("30s")),
				ScrapeTimeout:  ptr.To(cooprometheusv1.Duration("10s")),
				RelabelConfigs: []cooprometheusv1.RelabelConfig{
					{
						Action:       "replace",
						SourceLabels: []cooprometheusv1.LabelName{"__address__"},
						TargetLabel:  "instance",
					},
				},
				Params: map[string][]string{
					"match[]": {"{__name__=~\"foo.*\"}"},
				},
				StaticConfigs: []cooprometheusv1alpha1.StaticConfig{
					{
						Targets: []cooprometheusv1alpha1.Target{"localhost:9090"},
						Labels:  map[string]string{"env": "prod"},
					},
				},
			},
			expectedIssues: nil,
		},
		{
			name: "unparseable regex in relabeling",
			spec: &cooprometheusv1alpha1.ScrapeConfigSpec{
				RelabelConfigs: []cooprometheusv1.RelabelConfig{
					{
						Action: "replace",
						Regex:  "[",
					},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.relabelings[0].regex", reason: "InvalidRelabelRegex"},
			},
		},
		{
			name: "pointer identity gotcha: labeldrop with default separator must pass",
			spec: &cooprometheusv1alpha1.ScrapeConfigSpec{
				RelabelConfigs: []cooprometheusv1.RelabelConfig{
					{
						Action: "labeldrop",
						Regex:  "prom.*",
					},
				},
			},
			expectedIssues: nil,
		},
		{
			name: "hashmod with modulus 0 must fail",
			spec: &cooprometheusv1alpha1.ScrapeConfigSpec{
				RelabelConfigs: []cooprometheusv1.RelabelConfig{
					{
						Action:       "hashmod",
						SourceLabels: []cooprometheusv1.LabelName{"foo"},
						TargetLabel:  "bar",
						Modulus:      0,
					},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.relabelings[0]", reason: "InvalidRelabelConfig"},
			},
		},
		{
			name: "malformed params match[]",
			spec: &cooprometheusv1alpha1.ScrapeConfigSpec{
				Params: map[string][]string{
					"match[]": {"invalid{selector"},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.params[\"match[]\"][0]", reason: "InvalidMetricSelector"},
			},
		},
		{
			name: "scrapeTimeout exceeds scrapeInterval",
			spec: &cooprometheusv1alpha1.ScrapeConfigSpec{
				ScrapeInterval: ptr.To(cooprometheusv1.Duration("10s")),
				ScrapeTimeout:  ptr.To(cooprometheusv1.Duration("30s")),
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.scrapeTimeout", reason: "TimeoutExceedsInterval"},
			},
		},
		{
			name: "invalid static config target and label",
			spec: &cooprometheusv1alpha1.ScrapeConfigSpec{
				StaticConfigs: []cooprometheusv1alpha1.StaticConfig{
					{
						Targets: []cooprometheusv1alpha1.Target{""},
						Labels:  map[string]string{"invalid-label!": "valid-val"},
					},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.staticConfigs[0].labels.invalid-label!", reason: "InvalidLabelName"},
				{fieldPath: "spec.staticConfigs[0].targets[0]", reason: "InvalidTarget"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := ValidateScrapeConfigSpec(tt.spec)
			t.Logf("Issues: %+v", res.Issues)
			if len(tt.expectedIssues) == 0 {
				assert.True(t, res.Valid(), "expected valid, got: %s", res.Message(0))
			} else {
				assert.False(t, res.Valid())
				require.Len(t, res.Issues, len(tt.expectedIssues))
				for i, exp := range tt.expectedIssues {
					assert.Equal(t, exp.fieldPath, res.Issues[i].FieldPath)
					assert.Equal(t, exp.reason, res.Issues[i].Reason)
				}
			}
		})
	}
}

func TestValidatePrometheusRuleSpec(t *testing.T) {
	tests := []struct {
		name           string
		spec           *prometheusv1.PrometheusRuleSpec
		expectedIssues []struct {
			fieldPath string
			reason    string
		}
	}{
		{
			name: "valid alerting and recording rules",
			spec: &prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Name: "example-group",
						Rules: []prometheusv1.Rule{
							{
								Alert: "HighCpu",
								Expr:  intstr.FromString("rate(cpu[5m]) > 0.8"),
								For:   ptr.To(prometheusv1.Duration("5m")),
								Labels: map[string]string{
									"severity": "critical",
								},
								Annotations: map[string]string{
									"summary": "High CPU detected on {{ $labels.instance }}",
								},
							},
							{
								Record: "job:cpu:rate5m",
								Expr:   intstr.FromString("rate(cpu[5m])"),
							},
						},
					},
				},
			},
			expectedIssues: nil,
		},
		{
			name: "partial_response_strategy abort must not error (Thanos ruler compatibility)",
			spec: &prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Name:                    "thanos-group",
						PartialResponseStrategy: "abort",
						Rules: []prometheusv1.Rule{
							{
								Record: "foo:metric",
								Expr:   intstr.FromString("vector(1)"),
							},
						},
					},
				},
			},
			expectedIssues: nil,
		},
		{
			name: "recording rule carrying annotations must fail",
			spec: &prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Name: "invalid-record",
						Rules: []prometheusv1.Rule{
							{
								Record: "bad_record",
								Expr:   intstr.FromString("vector(1)"),
								Annotations: map[string]string{
									"invalid": "should not be on recording rule",
								},
							},
						},
					},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.groups[invalid-record].rules[0]", reason: "InvalidRule"},
			},
		},
		{
			name: "duplicate group name",
			spec: &prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Name: "dup-group",
						Rules: []prometheusv1.Rule{
							{Record: "rec1", Expr: intstr.FromString("vector(1)")},
						},
					},
					{
						Name: "dup-group",
						Rules: []prometheusv1.Rule{
							{Record: "rec2", Expr: intstr.FromString("vector(2)")},
						},
					},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.groups", reason: "MalformedRuleSpec"},
			},
		},
		{
			name: "unterminated template in alert annotation",
			spec: &prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Name: "bad-template",
						Rules: []prometheusv1.Rule{
							{
								Alert: "BadTmpl",
								Expr:  intstr.FromString("vector(1)"),
								Annotations: map[string]string{
									"summary": "unterminated {{ .Labels.foo",
								},
							},
						},
					},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.groups[bad-template].rules[0]", reason: "InvalidRule"},
			},
		},
		{
			name: "unparseable promql expr rate(x[)",
			spec: &prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Name: "bad-expr",
						Rules: []prometheusv1.Rule{
							{
								Alert: "SyntaxError",
								Expr:  intstr.FromString("rate(x[)"),
							},
						},
					},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.groups[bad-expr].rules[0]", reason: "InvalidRule"},
			},
		},
		{
			name: "empty group name produces MalformedRuleSpec",
			spec: &prometheusv1.PrometheusRuleSpec{
				Groups: []prometheusv1.RuleGroup{
					{
						Name: "",
						Rules: []prometheusv1.Rule{
							{
								Record: "num_rule",
								Expr:   intstr.FromString("vector(1)"),
							},
						},
					},
				},
			},
			expectedIssues: []struct {
				fieldPath string
				reason    string
			}{
				{fieldPath: "spec.groups", reason: "MalformedRuleSpec"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := ValidatePrometheusRuleSpec(tt.spec)
			t.Logf("Issues: %+v", res.Issues)
			if len(tt.expectedIssues) == 0 {
				assert.True(t, res.Valid(), "expected valid, got: %s", res.Message(0))
			} else {
				assert.False(t, res.Valid())
				require.Len(t, res.Issues, len(tt.expectedIssues))
				for i, exp := range tt.expectedIssues {
					assert.Equal(t, exp.fieldPath, res.Issues[i].FieldPath)
					assert.Equal(t, exp.reason, res.Issues[i].Reason)
				}
			}
		})
	}
}

// TestUpgradeCanary verifies that valid PrometheusRule specs serialize and parse without error.
// If future Prometheus or Prometheus Operator updates change yaml/json tags, this test will fail loudly.
func TestUpgradeCanary(t *testing.T) {
	spec := &prometheusv1.PrometheusRuleSpec{
		Groups: []prometheusv1.RuleGroup{
			{
				Name:                    "canary-group",
				Interval:                ptr.To(prometheusv1.Duration("30s")),
				PartialResponseStrategy: "abort",
				Rules: []prometheusv1.Rule{
					{
						Alert:         "CanaryAlert",
						Expr:          intstr.FromString("up == 0"),
						For:           ptr.To(prometheusv1.Duration("5m")),
						KeepFiringFor: ptr.To(prometheusv1.NonEmptyDuration("1m")),
						Labels: map[string]string{
							"severity": "warning",
						},
						Annotations: map[string]string{
							"description": "Instance {{ $labels.instance }} is down",
						},
					},
				},
			},
		},
	}

	b, err := sigYaml.Marshal(spec)
	require.NoError(t, err)

	_, errs := rulefmt.Parse(b, true, model.UTF8Validation, promqlParser, discardLogger)
	require.Empty(t, errs, "canary rule parsing failed: %v", errs)
}
