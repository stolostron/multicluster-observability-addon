// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/controllers/metricsvalidation"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func TestConfigValidation_Integration(t *testing.T) {
	testEnv := SetupTestEnv(t)
	ctx := t.Context()

	mgr, err := ctrl.NewManager(testEnv.Cfg, ctrl.Options{
		Scheme:     testEnv.Scheme,
		Cache:      addoncfg.GetCacheOptions(),
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Controller: ctrlconfig.Controller{SkipNameValidation: ptr.To(true)},
	})
	require.NoError(t, err)
	require.NoError(t, metricsvalidation.SetupWithManager(mgr, testr.New(t)))

	mgrCtx, cancelMgr := context.WithCancel(ctx)
	mgrErrCh := make(chan error, 1)
	go func() { mgrErrCh <- mgr.Start(mgrCtx) }()
	t.Cleanup(func() {
		cancelMgr()
		select {
		case mgrErr := <-mgrErrCh:
			assert.NoError(t, mgrErr, "controller manager exited with unexpected error")
		case <-time.After(5 * time.Second):
			t.Error("timed out waiting for controller manager to shutdown")
		}
	})

	if err := testEnv.K8sClient.Create(ctx, &corev1.Namespace{Name: config.HubInstallNamespace}); err != nil && !apierrors.IsAlreadyExists(err) {
		require.NoError(t, err)
	}

	labels := map[string]string{
		addoncfg.PartOfK8sLabelKey:    addoncfg.Name,
		addoncfg.ComponentK8sLabelKey: config.PlatformMetricsCollectorApp,
	}

	// waitForEvent polls the events of the hub namespace until one matches the object, type and reason.
	waitForEvent := func(t *testing.T, name, eventType, reason string) {
		t.Helper()
		err := wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, 15*time.Second, true, func(ctx context.Context) (bool, error) {
			var events corev1.EventList
			if listErr := testEnv.K8sClient.List(ctx, &events, client.InNamespace(config.HubInstallNamespace)); listErr != nil {
				return false, listErr
			}
			for _, e := range events.Items {
				if e.InvolvedObject.Name == name && e.Type == eventType && e.Reason == reason {
					return true, nil
				}
			}
			return false, nil
		})
		require.NoError(t, err, "timed out waiting for %s event %s on %s", eventType, reason, name)
	}

	t.Run("invalid ScrapeConfig gets a warning, then a normal event once fixed", func(t *testing.T) {
		sc := &cooprometheusv1alpha1.ScrapeConfig{
			Name:      "bad-sc",
			Namespace: config.HubInstallNamespace,
			Labels:    labels,
			Spec: cooprometheusv1alpha1.ScrapeConfigSpec{
				MetricRelabelConfigs: []cooprometheusv1.RelabelConfig{{Action: "keep", SourceLabels: []cooprometheusv1.LabelName{"__name__"}, Regex: "[a-z"}},
			},
		}
		require.NoError(t, testEnv.K8sClient.Create(ctx, sc))
		waitForEvent(t, sc.Name, corev1.EventTypeWarning, "InvalidRelabelRegex")

		sc.Spec.MetricRelabelConfigs[0].Regex = "[a-z]+"
		require.NoError(t, testEnv.K8sClient.Update(ctx, sc))
		waitForEvent(t, sc.Name, corev1.EventTypeNormal, metricsvalidation.ReasonConfigurationValid)
	})

	t.Run("user PrometheusRule with a too short interval gets a warning", func(t *testing.T) {
		pr := &prometheusv1.PrometheusRule{
			Name:      "fast-rule",
			Namespace: config.HubInstallNamespace,
			Labels:    labels,
			Spec: prometheusv1.PrometheusRuleSpec{Groups: []prometheusv1.RuleGroup{{
				Name:     "fast",
				Interval: ptr.To(prometheusv1.Duration("10s")),
				Rules:    []prometheusv1.Rule{{Record: "job:up:sum", Expr: intstr.FromString("sum(up) by (job)")}},
			}}},
		}
		require.NoError(t, testEnv.K8sClient.Create(ctx, pr))
		waitForEvent(t, pr.Name, corev1.EventTypeWarning, "EvaluationIntervalTooShort")
	})
}
