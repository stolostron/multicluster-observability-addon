// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package handlers

import (
	"regexp"
	"slices"

	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/addon/common"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (o *OptionsBuilder) buildHypershiftResources(opts *Options, clusterID string, configResources []client.Object) {
	etcdScrapeConfigs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](configResources, config.EtcdHcpUserWorkloadPrometheusMatchLabels)
	apiserverScrapeConfigs := common.FilterResourcesByLabelSelector[*cooprometheusv1alpha1.ScrapeConfig](configResources, config.ApiserverHcpUserWorkloadPrometheusMatchLabels)
	etcdRules := common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](configResources, config.EtcdHcpUserWorkloadPrometheusMatchLabels)
	apiserverRules := common.FilterResourcesByLabelSelector[*prometheusv1.PrometheusRule](configResources, config.ApiserverHcpUserWorkloadPrometheusMatchLabels)

	// Rules are delivered independently of the scrapeConfigs: they are evaluated on the spoke and the
	// endpoint-monitoring-operator derives the metrics kept by the HCP ServiceMonitors from them.
	opts.UserWorkloads.Rules = append(opts.UserWorkloads.Rules, etcdRules...)
	opts.UserWorkloads.Rules = append(opts.UserWorkloads.Rules, apiserverRules...)

	if len(etcdScrapeConfigs) == 0 && len(apiserverScrapeConfigs) == 0 {
		o.Logger.V(1).Info("no HCP scrapeConfigs found in configuration resources, skipping HCP scrapeConfigs")
		return
	}

	// Without the cluster ID, the federation filter below would drop every HCP series.
	if clusterID == "" {
		o.Logger.Info("managed cluster has no cluster ID, skipping HCP scrapeConfigs")
		return
	}

	hcpRelabelConfigs := []cooprometheusv1.RelabelConfig{
		// Keep only metrics scraped through ACM's own ServiceMonitors (managed by endpoint-monitoring-operator
		// on each cluster) which stamp both clusterID (hosted cluster) and managementclusterID (this cluster).
		{
			SourceLabels: []cooprometheusv1.LabelName{config.ClusterIDMetricLabel},
			Regex:        ".+",
			Action:       "keep",
		},
		{
			SourceLabels: []cooprometheusv1.LabelName{config.ManagementClusterIDMetricLabel},
			Regex:        regexp.QuoteMeta(clusterID),
			Action:       "keep",
		},
		// Mark the series so that the agent's write relabeling preserves the hosted cluster identity
		// for them only. See createWriteRelabelConfigs.
		{
			TargetLabel: config.HCPSourceMetricLabel,
			Action:      "replace",
			Replacement: ptr.To("true"),
		},
	}

	hcpScrapeConfigs := make([]*cooprometheusv1alpha1.ScrapeConfig, 0, len(etcdScrapeConfigs)+len(apiserverScrapeConfigs))
	for _, sc := range slices.Concat(etcdScrapeConfigs, apiserverScrapeConfigs) {
		scCopy := sc.DeepCopy()
		scCopy.Spec.MetricRelabelConfigs = append(scCopy.Spec.MetricRelabelConfigs, hcpRelabelConfigs...)
		hcpScrapeConfigs = append(hcpScrapeConfigs, scCopy)
	}

	opts.UserWorkloads.ScrapeConfigs = append(opts.UserWorkloads.ScrapeConfigs, hcpScrapeConfigs...)
}

// dropHCPSourceLabel returns copies of the scrapeConfigs that drop the HCP source marker from scraped
// series. This guarantees that only the HCP scrapeConfigs can produce marked series, so user workloads
// cannot set it to spoof another cluster's identity.
func dropHCPSourceLabel(scrapeConfigs []*cooprometheusv1alpha1.ScrapeConfig) []*cooprometheusv1alpha1.ScrapeConfig {
	if len(scrapeConfigs) == 0 {
		return scrapeConfigs
	}
	ret := make([]*cooprometheusv1alpha1.ScrapeConfig, 0, len(scrapeConfigs))
	for _, sc := range scrapeConfigs {
		scCopy := sc.DeepCopy()
		scCopy.Spec.MetricRelabelConfigs = append(scCopy.Spec.MetricRelabelConfigs, cooprometheusv1.RelabelConfig{
			Regex:  config.HCPSourceMetricLabel,
			Action: "labeldrop",
		})
		ret = append(ret, scCopy)
	}
	return ret
}
