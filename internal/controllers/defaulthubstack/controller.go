package defaulthubstack

import (
	"context"
	stderrors "errors"
	"fmt"
	"sync"
	"time"

	"github.com/go-logr/logr"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	persesv1 "github.com/perses/perses-operator/api/v1alpha1"
	uiplugin "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	chandlers "github.com/stolostron/multicluster-observability-addon/internal/coo/handlers"
	cooresource "github.com/stolostron/multicluster-observability-addon/internal/coo/resource"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	addonv1beta1 "open-cluster-management.io/api/addon/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

var managedByPredicate = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	UpdateFunc:  func(event.UpdateEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
	DeleteFunc: func(e event.DeleteEvent) bool {
		return e.Object.GetLabels()[addoncfg.ManagedByK8sLabelKey] == cooresource.ManagedByLabelValue
	},
}

var mcoaAODCPredicate = predicate.And(
	predicate.GenerationChangedPredicate{},
	predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj.GetNamespace() == addoncfg.InstallNamespace && obj.GetName() == addoncfg.Name
	}),
)

// DefaultHubStackReconciler watches hub-only COO resources (dashboards, datasources,
// UIPlugin) and re-reconciles them without triggering ManifestWork updates
// for all managed clusters.
type DefaultHubStackReconciler struct {
	client.Client
	APIReader   client.Reader
	Log         logr.Logger
	Scheme      *runtime.Scheme
	ctrl        controller.Controller
	cache       cache.Cache
	mapper      meta.RESTMapper
	mu          sync.RWMutex
	watchedGVKs map[schema.GroupVersionKind]bool
	// persesWait holds the reason of the current wait for the Perses API.
	persesWait string
}

func (r *DefaultHubStackReconciler) enqueueAODC() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(_ context.Context, _ client.Object) []reconcile.Request {
		return []reconcile.Request{{
			Namespace: addoncfg.InstallNamespace,
			Name:      addoncfg.Name,
		}}
	})
}

func SetupWithManager(mgr ctrl.Manager, logger logr.Logger) error {
	r := &DefaultHubStackReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Log:       logger.WithName("coo-hub"),
		Scheme:    mgr.GetScheme(),
		cache:     mgr.GetCache(),
		mapper:    mgr.GetRESTMapper(),
	}

	c, err := ctrl.NewControllerManagedBy(mgr).
		Named("default-hub-stack").
		For(&addonv1beta1.AddOnDeploymentConfig{}, builder.WithPredicates(mcoaAODCPredicate)).
		Watches(&corev1.ConfigMap{}, r.enqueueAODC(), builder.WithPredicates(chandlers.MetricsInspectorConfigMapPredicate()), builder.OnlyMetadata).
		Watches(&operatorsv1alpha1.Subscription{}, r.enqueueAODC(), builder.WithPredicates(chandlers.CooSubscriptionPredicate())).
		Build(r)
	if err != nil {
		return err
	}
	r.ctrl = c

	return nil
}

func (r *DefaultHubStackReconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	r.Log.V(2).Info("reconciliation triggered")

	var opts addon.Options
	aodc := &addonv1beta1.AddOnDeploymentConfig{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: addoncfg.InstallNamespace, Name: addoncfg.Name}, aodc); err != nil {
		if !errors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("failed to get AddOnDeploymentConfig: %w", err)
		}
		r.Log.Info("AddOnDeploymentConfig not found, reconciling with empty options to clean up hub resources")
	} else {
		var buildErr error
		opts, buildErr = addon.BuildOptions(aodc)
		if buildErr != nil {
			return ctrl.Result{}, reconcile.TerminalError(fmt.Errorf("failed to build addon options: %w", buildErr))
		}
	}

	reader := client.Reader(r.Client)
	if r.APIReader != nil {
		reader = r.APIReader
	}
	metricsInspectorDeployed, err := chandlers.IsMetricsInspectorDeployed(ctx, reader)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to check metrics inspector deployment: %w", err)
	}

	canManageCOO, err := chandlers.CanManageCOOOnTheHub(ctx, r.Client, r.Log)
	if err != nil {
		if stderrors.Is(err, addoncfg.ErrInvalidSubscriptionChannel) {
			return ctrl.Result{}, reconcile.TerminalError(fmt.Errorf("failed to check COO installation: %w", err))
		}
		return ctrl.Result{}, fmt.Errorf("failed to check COO installation: %w", err)
	}

	features := cooresource.EvaluateHubStackFeatures(opts)
	// Register dynamic watches for any CRDs currently available on the hub so their
	// informers are synced in the cache before HubResourceReconciler executes.
	_ = r.registerDynamicWatches(ctx, features)

	hubReconciler := &cooresource.HubResourceReconciler{
		Client:    r.Client,
		APIReader: reader,
		Logger:    r.Log,
		Opts:      opts,
	}
	if err := hubReconciler.Reconcile(ctx, metricsInspectorDeployed, canManageCOO); err != nil {
		if stderrors.Is(err, cooresource.ErrPersesAPINotReady) {
			r.logPersesWait(err.Error())
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
		return ctrl.Result{}, fmt.Errorf("failed to reconcile COO hub resources: %w", err)
	}
	// The hub reconciler checks the Perses API only while a feature uses Perses.
	r.endPersesWait(features.PersesEnabled)

	allWatchesBound := r.registerDynamicWatches(ctx, features)
	if !allWatchesBound {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	return ctrl.Result{}, nil
}

// logPersesWait logs a wait for the Perses API at the default verbosity when it
// starts or its reason changes, and at V(1) while the reason stays the same.
func (r *DefaultHubStackReconciler) logPersesWait(reason string) {
	r.mu.Lock()
	changed := r.persesWait != reason
	r.persesWait = reason
	r.mu.Unlock()

	if changed {
		r.Log.Info("waiting for Perses API", "reason", reason)
		return
	}
	r.Log.V(1).Info("waiting for Perses API", "reason", reason)
}

// endPersesWait logs once when the hub stack stops waiting for the Perses API:
// either the API is ready, or no enabled feature uses Perses any more. Reconcile
// calls it only after a successful pass, so a reconcile error keeps the wait open.
func (r *DefaultHubStackReconciler) endPersesWait(apiReady bool) {
	r.mu.Lock()
	waited := r.persesWait != ""
	r.persesWait = ""
	r.mu.Unlock()

	if !waited {
		return
	}
	if apiReady {
		r.Log.Info("finished waiting for Perses API")
		return
	}
	r.Log.Info("stopped waiting for Perses API", "reason", "no enabled feature uses Perses")
}

func (r *DefaultHubStackReconciler) registerDynamicWatches(ctx context.Context, features cooresource.HubStackFeatures) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.watchedGVKs == nil {
		r.watchedGVKs = make(map[schema.GroupVersionKind]bool)
	}

	enqueue := r.enqueueAODC()

	watchTargets := []struct {
		obj      client.Object
		gvk      schema.GroupVersionKind
		pred     predicate.Predicate
		required bool
	}{
		{
			obj:      &persesv1.PersesDashboard{},
			gvk:      schema.GroupVersionKind{Group: "perses.dev", Version: "v1alpha1", Kind: "PersesDashboard"},
			pred:     managedByPredicate,
			required: features.PersesEnabled,
		},
		{
			obj:      &persesv1.PersesDatasource{},
			gvk:      schema.GroupVersionKind{Group: "perses.dev", Version: "v1alpha1", Kind: "PersesDatasource"},
			pred:     managedByPredicate,
			required: features.PersesEnabled,
		},
		{
			obj:      &uiplugin.UIPlugin{},
			gvk:      schema.GroupVersionKind{Group: "observability.openshift.io", Version: "v1alpha1", Kind: "UIPlugin"},
			pred:     managedByPredicate,
			required: features.PersesEnabled || features.IncidentDetectionEnabled,
		},
	}

	allBound := true
	for _, w := range watchTargets {
		if r.watchedGVKs[w.gvk] {
			continue
		}

		if r.mapper == nil {
			if w.required {
				allBound = false
			}
			continue
		}

		if _, err := r.mapper.RESTMapping(w.gvk.GroupKind(), w.gvk.Version); err != nil {
			r.Log.V(2).Info("CRD not yet available", "kind", w.gvk.Kind)
			if w.required {
				allBound = false
			}
			continue
		}

		if r.ctrl == nil || r.cache == nil {
			if w.required {
				allBound = false
			}
			continue
		}

		// Ensure the informer is registered and synced in the cache before
		// HubResourceReconciler reads this GVK via the cached Client.
		informerCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := r.cache.GetInformer(informerCtx, w.obj)
		cancel()
		if err != nil {
			r.Log.Error(err, "failed to get informer for dynamic watch", "kind", w.gvk.Kind)
			if w.required {
				allBound = false
			}
			continue
		}

		if err := r.ctrl.Watch(source.Kind(r.cache, w.obj, enqueue, w.pred)); err != nil {
			r.Log.Error(err, "failed to register dynamic watch", "kind", w.gvk.Kind)
			if w.required {
				allBound = false
			}
			continue
		}

		r.watchedGVKs[w.gvk] = true
		r.Log.Info("registered dynamic watch", "kind", w.gvk.Kind)
	}

	return allBound
}
