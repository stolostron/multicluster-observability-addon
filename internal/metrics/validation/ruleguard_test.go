// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package validation

import (
	"testing"

	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestRuleGroupGuardrails(t *testing.T) {
	tests := []struct {
		name            string
		interval        *string
		limit           *int
		wantInterval    *string
		wantLimit       int
		wantIssueReason []string
	}{
		{
			name:         "unset interval and limit: limit defaulted silently",
			wantLimit:    MaxRuleGroupLimit,
			wantInterval: nil,
		},
		{
			name:         "interval at the minimum is kept",
			interval:     ptr.To("30s"),
			wantInterval: ptr.To("30s"),
			wantLimit:    MaxRuleGroupLimit,
		},
		{
			name:         "longer interval is kept",
			interval:     ptr.To("5m"),
			wantInterval: ptr.To("5m"),
			wantLimit:    MaxRuleGroupLimit,
		},
		{
			name:            "short interval is clamped",
			interval:        ptr.To("10s"),
			wantInterval:    ptr.To("30s"),
			wantLimit:       MaxRuleGroupLimit,
			wantIssueReason: []string{"EvaluationIntervalTooShort"},
		},
		{
			name:      "lower limit is kept",
			limit:     ptr.To(500),
			wantLimit: 500,
		},
		{
			name:            "higher limit is capped",
			limit:           ptr.To(MaxRuleGroupLimit + 1),
			wantLimit:       MaxRuleGroupLimit,
			wantIssueReason: []string{"RuleLimitTooHigh"},
		},
		{
			name:            "explicit unlimited is capped",
			limit:           ptr.To(0),
			wantLimit:       MaxRuleGroupLimit,
			wantIssueReason: []string{"RuleLimitTooHigh"},
		},
		{
			name:            "both violations",
			interval:        ptr.To("1s"),
			limit:           ptr.To(1_000_000),
			wantInterval:    ptr.To("30s"),
			wantLimit:       MaxRuleGroupLimit,
			wantIssueReason: []string{"EvaluationIntervalTooShort", "RuleLimitTooHigh"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			group := prometheusv1.RuleGroup{Name: "g", Limit: tt.limit}
			if tt.interval != nil {
				group.Interval = ptr.To(prometheusv1.Duration(*tt.interval))
			}
			spec := prometheusv1.PrometheusRuleSpec{Groups: []prometheusv1.RuleGroup{group}}
			original := *spec.DeepCopy()

			enforced := EnforcePrometheusRuleGuardrails(spec)
			assert.Equal(t, original, spec, "input must not be mutated")
			require.Len(t, enforced.Groups, 1)
			if tt.wantInterval == nil {
				assert.Nil(t, enforced.Groups[0].Interval)
			} else {
				require.NotNil(t, enforced.Groups[0].Interval)
				assert.Equal(t, *tt.wantInterval, string(*enforced.Groups[0].Interval))
			}
			require.NotNil(t, enforced.Groups[0].Limit)
			assert.Equal(t, tt.wantLimit, *enforced.Groups[0].Limit)

			res := ValidatePrometheusRuleGuardrails(&spec)
			var reasons []string
			for _, issue := range res.Issues {
				reasons = append(reasons, issue.Reason)
			}
			assert.ElementsMatch(t, tt.wantIssueReason, reasons)

			// The enforced spec must not be reported anymore.
			assert.True(t, ValidatePrometheusRuleGuardrails(&enforced).Valid())
		})
	}
}

func TestEnforceCOOPrometheusRuleGuardrails(t *testing.T) {
	spec := cooprometheusv1.PrometheusRuleSpec{Groups: []cooprometheusv1.RuleGroup{{
		Name:     "g",
		Interval: ptr.To(cooprometheusv1.Duration("5s")),
		Limit:    ptr.To(MaxRuleGroupLimit * 2),
	}}}

	enforced := EnforceCOOPrometheusRuleGuardrails(spec)
	assert.Equal(t, cooprometheusv1.Duration("30s"), *enforced.Groups[0].Interval)
	assert.Equal(t, MaxRuleGroupLimit, *enforced.Groups[0].Limit)
	assert.Equal(t, cooprometheusv1.Duration("5s"), *spec.Groups[0].Interval, "input must not be mutated")
}

func TestIsMCOManaged(t *testing.T) {
	isController := true
	assert.False(t, IsMCOManaged(&metav1.ObjectMeta{}))
	assert.False(t, IsMCOManaged(&metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{Kind: "MultiClusterObservability"}}}), "a non-controller owner reference is not enough")
	assert.False(t, IsMCOManaged(&metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{Kind: "ClusterManagementAddOn", Controller: &isController}}}))
	assert.True(t, IsMCOManaged(&metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{Kind: "MultiClusterObservability", Controller: &isController}}}))
}
