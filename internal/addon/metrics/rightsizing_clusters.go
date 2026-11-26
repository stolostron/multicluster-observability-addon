// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/go-logr/logr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/client_golang/prometheus"
	addoncfg "github.com/stolostron/multicluster-observability-addon/internal/addon/config"
	"github.com/stolostron/multicluster-observability-addon/internal/analytics/rightsizing"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	workv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
)

// rightSizingRuleKinds maps each right-sizing PrometheusRule name to its kind label value.
var rightSizingRuleKinds = map[string]string{
	rightsizing.NamespacePrometheusRuleName:      "namespace",
	rightsizing.VirtualizationPrometheusRuleName: "virtualization",
	rightsizing.WorkloadPrometheusRuleName:       "workload",
	rightsizing.PodPrometheusRuleName:            "pod",
}

// All 4 rule names start with this prefix; it skips the JSON decode for every other manifest.
var rightSizingRuleNamePrefix = []byte("acm-rs-")

var rightSizingManagedClustersDesc = prometheus.NewDesc(
	"acm_rightsizing_recommendation_managed_clusters",
	"Number of managed clusters whose addon ManifestWork holds the right-sizing recommendation rule of a kind.",
	[]string{"kind"}, nil,
)

// RightSizingClustersCollector counts, per right-sizing kind, the managed clusters whose addon
// ManifestWork holds that kind's PrometheusRule. It counts on every scrape, from the cache, and keeps
// no per-cluster state, so a removed cluster stops counting at the next scrape.
type RightSizingClustersCollector struct {
	reader client.Reader
	log    logr.Logger
}

// RegisterRightSizingClustersCollector registers the collector in the controller-runtime registry.
func RegisterRightSizingClustersCollector(reader client.Reader, log logr.Logger) {
	crmetrics.Registry.MustRegister(&RightSizingClustersCollector{reader: reader, log: log})
}

func (c *RightSizingClustersCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- rightSizingManagedClustersDesc
}

func (c *RightSizingClustersCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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

	clusters := make(map[string]map[string]struct{}, len(rightSizingRuleKinds))
	for _, kind := range rightSizingRuleKinds {
		clusters[kind] = map[string]struct{}{}
	}

	for i := range works.Items {
		mw := &works.Items[i]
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
			if kind, ok := rightSizingRuleKinds[obj.Name]; ok {
				// The framework can split a cluster's manifests over several works: count the cluster once.
				clusters[kind][mw.Namespace] = struct{}{}
			}
		}
	}

	for kind, names := range clusters {
		ch <- prometheus.MustNewConstMetric(rightSizingManagedClustersDesc, prometheus.GaugeValue, float64(len(names)), kind)
	}
}
