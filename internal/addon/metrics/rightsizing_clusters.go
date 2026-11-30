// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/go-logr/logr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/client_golang/prometheus"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/analytics/rightsizing"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
)

// rightSizingRuleKinds maps each right-sizing PrometheusRule name to its kind label value.
var rightSizingRuleKinds = map[string]string{
	rightsizing.NamespacePrometheusRuleName:      rightsizing.NamespaceKind,
	rightsizing.VirtualizationPrometheusRuleName: rightsizing.VirtualizationKind,
	rightsizing.WorkloadPrometheusRuleName:       rightsizing.WorkloadKind,
	rightsizing.PodPrometheusRuleName:            rightsizing.PodKind,
}

// All 4 rule names start with this prefix; it skips the JSON decode for every other manifest.
var rightSizingRuleNamePrefix = []byte("acm-rs-")

// rightSizingListTimeout bounds how long the cache List in Collect waits for the ManifestWork informer to
// sync. Before the sync, the List blocks until the sync or the end of its ctx, and /metrics waits for the
// slowest collector. The MCO ServiceMonitor gives a scrape 10s, so the List gives up well before that: a List
// still waiting for the sync then drops only this metric, not the whole scrape with every other MCOA series.
// After the sync, the List ignores its ctx, so the timeout does not bound the walk over the cached works,
// and it never bounds the decode after the List.
const rightSizingListTimeout = 2 * time.Second

var rightSizingManagedClustersDesc = prometheus.NewDesc(
	"acm_rightsizing_recommendation_managed_clusters",
	"Number of managed clusters whose addon ManifestWork holds the right-sizing recommendation rule of a kind.",
	[]string{"kind"}, nil,
)

// RightSizingClustersCollector counts, per right-sizing kind, the managed clusters whose addon
// ManifestWork holds that kind's PrometheusRule. It lists the works from the cache on every scrape. It
// decodes a work's manifests only when the work's UID or generation changes. It keeps the kinds of the works
// of the last List only, so its memo does not grow with deleted works.
type RightSizingClustersCollector struct {
	reader client.Reader
	log    logr.Logger

	// mu guards works. Each Prometheus replica scrapes on its own, so Collect can run concurrently.
	mu    sync.Mutex
	works map[types.NamespacedName]rightSizingWorkKinds
}

// rightSizingWorkKinds holds the kinds whose rule one version of a work holds.
type rightSizingWorkKinds struct {
	uid        types.UID
	generation int64
	kinds      []string
}

// NewRightSizingClustersCollector returns a collector that lists ManifestWorks with reader, the manager's cache.
func NewRightSizingClustersCollector(reader client.Reader, log logr.Logger) *RightSizingClustersCollector {
	return &RightSizingClustersCollector{reader: reader, log: log}
}

// RegisterRightSizingClustersCollector registers a collector in the controller-runtime registry, which the
// manager's metrics server serves. It returns the collector, so a test can unregister it.
func RegisterRightSizingClustersCollector(reader client.Reader, log logr.Logger) (*RightSizingClustersCollector, error) {
	c := NewRightSizingClustersCollector(reader, log)
	if err := crmetrics.Registry.Register(c); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *RightSizingClustersCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- rightSizingManagedClustersDesc
}

func (c *RightSizingClustersCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), rightSizingListTimeout)
	defer cancel()

	works := &workv1.ManifestWorkList{}
	// Read-only pass over the cached objects, so skip the deep copy.
	if err := c.reader.List(ctx, works,
		client.MatchingLabels{addoncfg.LabelOCMAddonName: addoncfg.Name},
		client.UnsafeDisableDeepCopy,
	); err != nil {
		// Emit no series rather than false zeros.
		c.log.Error(err, "failed to list ManifestWorks for the right-sizing cluster count")
		return
	}

	for kind, n := range c.countClusters(works.Items) {
		ch <- prometheus.MustNewConstMetric(rightSizingManagedClustersDesc, prometheus.GaugeValue, float64(n), kind)
	}
}

// countClusters returns, per kind, the number of clusters whose works hold the kind's rule. It reuses the
// kinds of every work whose UID and generation have not changed since the last call, and forgets the works
// that are no longer listed.
func (c *RightSizingClustersCollector) countClusters(works []workv1.ManifestWork) map[string]int {
	clusters := make(map[string]map[string]struct{}, len(rightSizingRuleKinds))
	for _, kind := range rightSizingRuleKinds {
		clusters[kind] = map[string]struct{}{}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	listed := make(map[types.NamespacedName]rightSizingWorkKinds, len(works))
	for i := range works {
		mw := &works[i]
		if mw.DeletionTimestamp != nil {
			// The work agent is removing the work's objects from the cluster.
			continue
		}
		key := types.NamespacedName{Namespace: mw.Namespace, Name: mw.Name}
		wk, ok := c.works[key]
		if !ok || wk.uid != mw.UID || wk.generation != mw.Generation {
			wk = rightSizingWorkKinds{uid: mw.UID, generation: mw.Generation, kinds: rightSizingKindsIn(mw)}
		}
		listed[key] = wk
		for _, kind := range wk.kinds {
			// The framework can split a cluster's manifests over several works: count the cluster once.
			clusters[kind][mw.Namespace] = struct{}{}
		}
	}
	c.works = listed

	counts := make(map[string]int, len(clusters))
	for kind, names := range clusters {
		counts[kind] = len(names)
	}
	return counts
}

// rightSizingKindsIn returns the kinds whose right-sizing PrometheusRule the work holds.
func rightSizingKindsIn(mw *workv1.ManifestWork) []string {
	var kinds []string
	for _, m := range mw.Spec.Workload.Manifests {
		if !bytes.Contains(m.Raw, rightSizingRuleNamePrefix) {
			continue
		}
		obj := &metav1.PartialObjectMetadata{}
		if err := json.Unmarshal(m.Raw, obj); err != nil {
			continue
		}
		gvk := obj.GroupVersionKind()
		if gvk.Group != prometheusv1.SchemeGroupVersion.Group || gvk.Kind != prometheusv1.PrometheusRuleKind ||
			obj.Namespace != rightsizing.MonitoringNamespace {
			continue
		}
		if kind, ok := rightSizingRuleKinds[obj.Name]; ok && !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}
