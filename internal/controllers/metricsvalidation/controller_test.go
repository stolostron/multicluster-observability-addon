// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metricsvalidation

import (
	"context"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/client_golang/prometheus/testutil"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/addon/metrics"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/validation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

var mcoaLabels = map[string]string{
	addoncfg.PartOfK8sLabelKey:    addoncfg.Name,
	addoncfg.ComponentK8sLabelKey: config.PlatformMetricsCollectorApp,
}

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, cooprometheusv1alpha1.AddToScheme(s))
	require.NoError(t, prometheusv1.AddToScheme(s))
	return s
}

func newScrapeConfig(name, regex string) *cooprometheusv1alpha1.ScrapeConfig {
	return &cooprometheusv1alpha1.ScrapeConfig{
		Name:       name,
		Namespace:  config.HubInstallNamespace,
		Generation: 1,
		Labels:     mcoaLabels,
		Spec: cooprometheusv1alpha1.ScrapeConfigSpec{
			MetricRelabelConfigs: []cooprometheusv1.RelabelConfig{{Action: "keep", SourceLabels: []cooprometheusv1.LabelName{"__name__"}, Regex: regex}},
		},
	}
}

func newSCReconciler(c client.Client, recorder record.EventRecorder) *configReconciler[*cooprometheusv1alpha1.ScrapeConfig] {
	return &configReconciler[*cooprometheusv1alpha1.ScrapeConfig]{
		client:   c,
		recorder: recorder,
		log:      logr.Discard(),
		tracker:  newTracker(),
		gr:       scrapeConfigGR,
		newObj:   func() *cooprometheusv1alpha1.ScrapeConfig { return &cooprometheusv1alpha1.ScrapeConfig{} },
		validate: func(sc *cooprometheusv1alpha1.ScrapeConfig) validation.Result {
			return validation.ValidateScrapeConfigSpec(&sc.Spec)
		},
	}
}

func drainEvents(recorder *record.FakeRecorder) []string {
	var events []string
	for {
		select {
		case e := <-recorder.Events:
			events = append(events, e)
		default:
			return events
		}
	}
}

func request(name string) ctrl.Request {
	return ctrl.Request{Namespace: config.HubInstallNamespace, Name: name}
}

func TestScrapeConfigLifecycle(t *testing.T) {
	ctx := context.Background()
	sc := newScrapeConfig("sc", "[a-z")
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(sc).Build()
	recorder := record.NewFakeRecorder(10)
	r := newSCReconciler(c, recorder)
	gauge := func(result string) float64 {
		return testutil.ToFloat64(metrics.ConfigValidationResources.WithLabelValues(scrapeConfigGR.Group, scrapeConfigGR.Resource, result))
	}

	// Invalid: warning event, periodic re-check.
	res, err := r.Reconcile(ctx, request("sc"))
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: reemitPeriod}, res)
	events := drainEvents(recorder)
	require.Len(t, events, 1)
	assert.True(t, strings.HasPrefix(events[0], "Warning InvalidRelabelRegex spec.metricRelabelings[0].regex"), events[0])
	assert.InDelta(t, 1, gauge("invalid"), 0)

	// Still invalid on the periodic re-check: the warning is emitted again.
	_, err = r.Reconcile(ctx, request("sc"))
	require.NoError(t, err)
	require.Len(t, drainEvents(recorder), 1)

	// Fixed: a single Normal event, no more re-checks.
	var current cooprometheusv1alpha1.ScrapeConfig
	require.NoError(t, c.Get(ctx, request("sc").NamespacedName, &current))
	current.Spec.MetricRelabelConfigs[0].Regex = "[a-z]+"
	require.NoError(t, c.Update(ctx, &current))

	res, err = r.Reconcile(ctx, request("sc"))
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, res)
	assert.Equal(t, []string{"Normal ConfigurationValid Configuration is valid"}, drainEvents(recorder))
	assert.InDelta(t, 1, gauge("valid"), 0)
	assert.Equal(t, 1, testutil.CollectAndCount(metrics.ConfigValidationResources), "the invalid series must be dropped")

	_, err = r.Reconcile(ctx, request("sc"))
	require.NoError(t, err)
	assert.Empty(t, drainEvents(recorder), "valid configurations are not reported repeatedly")

	// Deleted: forgotten.
	require.NoError(t, c.Delete(ctx, &current))
	_, err = r.Reconcile(ctx, request("sc"))
	require.NoError(t, err)
	assert.Empty(t, drainEvents(recorder))
	assert.Equal(t, 0, testutil.CollectAndCount(metrics.ConfigValidationResources))
}

func TestScrapeConfigValidAtFirstSight(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(newScrapeConfig("sc", "up|node_.*")).Build()
	recorder := record.NewFakeRecorder(10)

	res, err := newSCReconciler(c, recorder).Reconcile(context.Background(), request("sc"))
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, res)
	assert.Empty(t, drainEvents(recorder), "no Normal event without a prior invalid state")
}

func TestReconcileIgnoresOtherNamespaces(t *testing.T) {
	spokeCopy := newScrapeConfig("sc", "[a-z")
	spokeCopy.Namespace = "open-cluster-management-agent-addon"
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(spokeCopy).Build()
	recorder := record.NewFakeRecorder(10)

	_, err := newSCReconciler(c, recorder).Reconcile(context.Background(), ctrl.Request{Namespace: spokeCopy.Namespace, Name: spokeCopy.Name})
	require.NoError(t, err)
	assert.Empty(t, drainEvents(recorder))
}

func TestValidatePrometheusRule(t *testing.T) {
	spec := prometheusv1.PrometheusRuleSpec{Groups: []prometheusv1.RuleGroup{{
		Name:     "fast",
		Interval: ptr.To(prometheusv1.Duration("10s")),
		Rules:    []prometheusv1.Rule{{Record: "job:up:sum", Expr: intstr.FromString("sum(up) by (job)")}},
	}}}

	res := validatePrometheusRule(&prometheusv1.PrometheusRule{Name: "user", Spec: spec})
	require.False(t, res.Valid())
	assert.Equal(t, "EvaluationIntervalTooShort", res.Reason())

	mcoDefault := &prometheusv1.PrometheusRule{
		Name:            "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "MultiClusterObservability", Name: "observability", Controller: ptr.To(true)}},
		Spec:            spec,
	}
	assert.True(t, validatePrometheusRule(mcoDefault).Valid(), "MCO defaults are exempt from guardrails")

	broken := &prometheusv1.PrometheusRule{Name: "broken", Spec: prometheusv1.PrometheusRuleSpec{Groups: []prometheusv1.RuleGroup{{
		Name:  "g",
		Rules: []prometheusv1.Rule{{Record: "x", Expr: intstr.FromString("sum(up{)")}},
	}}}}
	assert.False(t, validatePrometheusRule(broken).Valid(), "syntax errors are reported, the admission webhook being a soft dependency")
}

func TestMCOAConfigPredicate(t *testing.T) {
	tests := map[string]struct {
		namespace string
		labels    map[string]string
		owners    []metav1.OwnerReference
		want      bool
	}{
		"user-defined": {namespace: config.HubInstallNamespace, labels: mcoaLabels, want: true},
		"MCO default without part-of label": {
			namespace: config.HubInstallNamespace,
			labels:    map[string]string{addoncfg.ComponentK8sLabelKey: config.UserWorkloadMetricsCollectorApp},
			owners:    []metav1.OwnerReference{{Kind: "MultiClusterObservability", Controller: ptr.To(true)}},
			want:      true,
		},
		"spoke copy in another namespace": {namespace: "open-cluster-management-agent-addon", labels: mcoaLabels},
		"unknown component":               {namespace: config.HubInstallNamespace, labels: map[string]string{addoncfg.PartOfK8sLabelKey: addoncfg.Name, addoncfg.ComponentK8sLabelKey: "other"}},
		"not part of MCOA":                {namespace: config.HubInstallNamespace, labels: map[string]string{addoncfg.ComponentK8sLabelKey: config.PlatformMetricsCollectorApp}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			obj := &prometheusv1.PrometheusRule{Name: "r", Namespace: tt.namespace, Labels: tt.labels, OwnerReferences: tt.owners}
			assert.Equal(t, tt.want, mcoaConfigPredicate.Create(event.CreateEvent{Object: obj}))
		})
	}
}
