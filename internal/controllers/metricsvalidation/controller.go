// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metricsvalidation

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/validation"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	// reemitPeriod re-validates invalid configurations so that their Warning event outlives the
	// API server event TTL (1h by default). Repeated identical events are aggregated by the event
	// recorder into a count increment on the same Event object.
	reemitPeriod = time.Hour

	ReasonConfigurationValid = "ConfigurationValid"
	maxEventMessage          = 1024
)

var (
	scrapeConfigGR   = schema.GroupResource{Group: cooprometheusv1alpha1.SchemeGroupVersion.Group, Resource: cooprometheusv1alpha1.ScrapeConfigName}
	prometheusRuleGR = schema.GroupResource{Group: prometheusv1.SchemeGroupVersion.Group, Resource: prometheusv1.PrometheusRuleName}
)

// SetupWithManager registers the validation of the metrics configuration resources (ScrapeConfigs
// and PrometheusRules) of the hub. Results are reported as events on the resources: validation
// only depends on the resource spec, so each resource is evaluated once per spec change, whatever
// the number of managed clusters it is deployed to.
func SetupWithManager(mgr ctrl.Manager, logger logr.Logger) error {
	l := logger.WithName("metricsvalidation")
	// The events.k8s.io recorder requires RBAC that MCO does not grant to MCOA yet; core events are
	// already allowed.
	// TODO: switch to mgr.GetEventRecorder once MCO grants events.k8s.io permissions (ACM-53172).
	recorder := mgr.GetEventRecorderFor(addoncfg.Name) //nolint:staticcheck
	tracker := newTracker()

	scReconciler := &configReconciler[*cooprometheusv1alpha1.ScrapeConfig]{
		client:   mgr.GetClient(),
		recorder: recorder,
		log:      l.WithValues("resource", scrapeConfigGR.String()),
		tracker:  tracker,
		gr:       scrapeConfigGR,
		newObj:   func() *cooprometheusv1alpha1.ScrapeConfig { return &cooprometheusv1alpha1.ScrapeConfig{} },
		validate: func(sc *cooprometheusv1alpha1.ScrapeConfig) validation.Result {
			return validation.ValidateScrapeConfigSpec(&sc.Spec)
		},
	}
	if err := ctrl.NewControllerManagedBy(mgr).
		Named("metrics-scrapeconfig-validation").
		For(&cooprometheusv1alpha1.ScrapeConfig{}, builder.WithPredicates(predicate.GenerationChangedPredicate{}, mcoaConfigPredicate)).
		Complete(scReconciler); err != nil {
		return fmt.Errorf("failed to set up ScrapeConfig validation: %w", err)
	}

	prReconciler := &configReconciler[*prometheusv1.PrometheusRule]{
		client:   mgr.GetClient(),
		recorder: recorder,
		log:      l.WithValues("resource", prometheusRuleGR.String()),
		tracker:  tracker,
		gr:       prometheusRuleGR,
		newObj:   func() *prometheusv1.PrometheusRule { return &prometheusv1.PrometheusRule{} },
		validate: validatePrometheusRule,
	}
	if err := ctrl.NewControllerManagedBy(mgr).
		Named("metrics-prometheusrule-validation").
		For(&prometheusv1.PrometheusRule{}, builder.WithPredicates(predicate.GenerationChangedPredicate{}, mcoaConfigPredicate)).
		Complete(prReconciler); err != nil {
		return fmt.Errorf("failed to set up PrometheusRule validation: %w", err)
	}

	return nil
}

// mcoaConfigPredicate selects the configuration resources deployed by MCOA: resources of the hub
// install namespace with a metrics collector component label, either MCO defaults or user-defined
// resources labeled as part of MCOA. When the hub is also a managed cluster, the spoke copies of
// these resources live on the same API server, in another namespace: they are excluded.
var mcoaConfigPredicate = predicate.NewPredicateFuncs(func(obj client.Object) bool {
	if obj.GetNamespace() != config.HubInstallNamespace {
		return false
	}
	labels := obj.GetLabels()
	switch labels[addoncfg.ComponentK8sLabelKey] {
	case config.PlatformMetricsCollectorApp,
		config.UserWorkloadMetricsCollectorApp,
		config.EtcdHcpUserWorkloadPrometheusMatchLabels[addoncfg.ComponentK8sLabelKey],
		config.ApiserverHcpUserWorkloadPrometheusMatchLabels[addoncfg.ComponentK8sLabelKey]:
	default:
		return false
	}
	return labels[addoncfg.PartOfK8sLabelKey] == addoncfg.Name || validation.IsMCOManaged(obj)
})

// validatePrometheusRule checks the rule syntax and, for user-defined rules, reports the settings
// overridden by the guardrails enforced when the rule is deployed.
func validatePrometheusRule(pr *prometheusv1.PrometheusRule) validation.Result {
	res := validation.ValidatePrometheusRuleSpec(&pr.Spec)
	if validation.IsMCOManaged(pr) {
		return res
	}
	return validation.Merge(res, validation.ValidatePrometheusRuleGuardrails(&pr.Spec))
}

// configReconciler validates one kind of metrics configuration resource and reports the result as
// events. Only transitions are logged: becoming invalid (or found invalid at startup) and becoming
// valid again.
type configReconciler[T client.Object] struct {
	client   client.Client
	recorder record.EventRecorder
	log      logr.Logger
	tracker  *tracker
	gr       schema.GroupResource
	newObj   func() T
	validate func(T) validation.Result
}

func (r *configReconciler[T]) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Namespace != config.HubInstallNamespace {
		return ctrl.Result{}, nil
	}
	key := configKey{gr: r.gr, nn: req.NamespacedName}

	obj := r.newObj()
	if err := r.client.Get(ctx, req.NamespacedName, obj); err != nil {
		if apierrors.IsNotFound(err) {
			r.tracker.forget(key)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("failed to get %s %s: %w", r.gr, req.NamespacedName, err)
	}

	res := r.validate(obj)
	previous := r.tracker.record(key, res.Valid())

	if res.Valid() {
		if previous == stateInvalid {
			r.log.Info("metrics configuration is valid again", "namespace", req.Namespace, "name", req.Name, "generation", obj.GetGeneration())
			r.recorder.Event(obj, corev1.EventTypeNormal, ReasonConfigurationValid, "Configuration is valid")
		}
		return ctrl.Result{}, nil
	}

	if previous == stateInvalid {
		r.log.V(2).Info("metrics configuration is still invalid", "namespace", req.Namespace, "name", req.Name, "generation", obj.GetGeneration())
	} else {
		r.log.Info("invalid metrics configuration", "namespace", req.Namespace, "name", req.Name, "generation", obj.GetGeneration(), "reasons", issueReasons(res))
	}
	r.recorder.Event(obj, corev1.EventTypeWarning, res.Reason(), res.Message(maxEventMessage))

	return ctrl.Result{RequeueAfter: reemitPeriod}, nil
}

func issueReasons(res validation.Result) string {
	reasons := make([]string, 0, len(res.Issues))
	for _, issue := range res.Issues {
		reasons = append(reasons, issue.FieldPath+": "+issue.Reason)
	}
	return strings.Join(reasons, ", ")
}

type configKey struct {
	gr schema.GroupResource
	nn types.NamespacedName
}
