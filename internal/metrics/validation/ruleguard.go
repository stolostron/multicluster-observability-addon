// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package validation

import (
	"time"

	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/common/model"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

// Guardrails applied to user-defined PrometheusRules. On OpenShift spokes, platform rules are
// evaluated by the cluster's own platform Prometheus, and a single hub rule is fanned out to every
// cluster of the placement: a careless rule can degrade monitoring fleet-wide.
const (
	// MinRuleGroupInterval matches the default evaluation interval of the OpenShift platform Prometheus.
	MinRuleGroupInterval = model.Duration(30 * time.Second)
	// MaxRuleGroupLimit caps the series produced by a recording rule (or alerts by an alerting rule).
	// Exceeding it fails the whole rule evaluation, so it targets runaway cardinality rather than
	// regular per-pod aggregations.
	MaxRuleGroupLimit = 10000
)

const mcoKind = "MultiClusterObservability"

// IsMCOManaged reports whether obj is a default configuration controlled by MCO. Those are vetted
// and exempt from guardrails: some default recording rules scale with the cluster size and would
// break under a fixed series limit.
func IsMCOManaged(obj metav1.Object) bool {
	owner := metav1.GetControllerOfNoCopy(obj)
	return owner != nil && owner.Kind == mcoKind
}

// ruleGroupGuard is the subset of rule group fields covered by the guardrails, shared by the
// monitoring.coreos.com and monitoring.rhobs RuleGroup types.
type ruleGroupGuard struct {
	interval *string
	limit    *int
}

// enforce clamps the group interval to MinRuleGroupInterval and the limit to MaxRuleGroupLimit,
// defaulting an unset limit to MaxRuleGroupLimit. It returns the adjusted values.
func (g ruleGroupGuard) enforce() (*string, *int) {
	interval := g.interval
	if g.interval != nil && *g.interval != "" {
		if d, err := model.ParseDuration(*g.interval); err == nil && d < MinRuleGroupInterval {
			interval = ptr.To(MinRuleGroupInterval.String())
		}
	}

	limit := ptr.To(MaxRuleGroupLimit)
	if g.limit != nil && *g.limit > 0 && *g.limit < MaxRuleGroupLimit {
		limit = ptr.To(*g.limit)
	}
	return interval, limit
}

func durationPtr[T ~string](d *T) *string {
	if d == nil {
		return nil
	}
	return ptr.To(string(*d))
}

// EnforcePrometheusRuleGuardrails returns a copy of spec with every group interval raised to at
// least MinRuleGroupInterval and every group limit capped at MaxRuleGroupLimit.
func EnforcePrometheusRuleGuardrails(spec prometheusv1.PrometheusRuleSpec) prometheusv1.PrometheusRuleSpec {
	out := *spec.DeepCopy()
	for i := range out.Groups {
		g := &out.Groups[i]
		interval, limit := ruleGroupGuard{interval: durationPtr(g.Interval), limit: g.Limit}.enforce()
		if interval != nil {
			g.Interval = ptr.To(prometheusv1.Duration(*interval))
		}
		g.Limit = limit
	}
	return out
}

// EnforceCOOPrometheusRuleGuardrails is the monitoring.rhobs equivalent of EnforcePrometheusRuleGuardrails.
func EnforceCOOPrometheusRuleGuardrails(spec cooprometheusv1.PrometheusRuleSpec) cooprometheusv1.PrometheusRuleSpec {
	out := *spec.DeepCopy()
	for i := range out.Groups {
		g := &out.Groups[i]
		interval, limit := ruleGroupGuard{interval: durationPtr(g.Interval), limit: g.Limit}.enforce()
		if interval != nil {
			g.Interval = ptr.To(cooprometheusv1.Duration(*interval))
		}
		g.Limit = limit
	}
	return out
}
