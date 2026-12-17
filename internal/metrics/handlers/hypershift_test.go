// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package handlers

import (
	"strings"
	"testing"

	"github.com/go-logr/logr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/relabel"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testSpokeName = "spoke"
	testSpokeID   = "spoke-id"
)

func TestBuildHypershiftResources(t *testing.T) {
	t.Parallel()

	newScrapeConfig := func(name string, labels map[string]string) *cooprometheusv1alpha1.ScrapeConfig {
		return &cooprometheusv1alpha1.ScrapeConfig{
			Name:   name,
			Labels: labels,
		}
	}
	newRule := func(name string, labels map[string]string) *prometheusv1.PrometheusRule {
		return &prometheusv1.PrometheusRule{
			Name:   name,
			Labels: labels,
		}
	}

	t.Run("delivers HCP scrapeConfigs with federation filter, HCP marker and HCP rules", func(t *testing.T) {
		t.Parallel()

		etcdSC := newScrapeConfig("etcd-sc", config.EtcdHcpUserWorkloadPrometheusMatchLabels)
		apiserverSC := newScrapeConfig("apiserver-sc", config.ApiserverHcpUserWorkloadPrometheusMatchLabels)
		configResources := []client.Object{
			etcdSC,
			apiserverSC,
			newScrapeConfig("uwl-sc", config.UserWorkloadPrometheusMatchLabels), // unrelated, must be ignored
			newRule("etcd-rule", config.EtcdHcpUserWorkloadPrometheusMatchLabels),
			newRule("apiserver-rule", config.ApiserverHcpUserWorkloadPrometheusMatchLabels),
		}

		o := &OptionsBuilder{Logger: logr.Discard()}
		opts := &Options{}
		o.buildHypershiftResources(opts, testSpokeID, configResources)

		// Only HCP scrapeConfigs are delivered.
		require.Len(t, opts.UserWorkloads.ScrapeConfigs, 2)
		names := []string{opts.UserWorkloads.ScrapeConfigs[0].Name, opts.UserWorkloads.ScrapeConfigs[1].Name}
		assert.ElementsMatch(t, []string{"etcd-sc", "apiserver-sc"}, names)

		// Both HCP rules are delivered.
		require.Len(t, opts.UserWorkloads.Rules, 2)

		// The federation filter and the HCP marker are baked into each HCP scrapeConfig without mutating inputs.
		for _, sc := range opts.UserWorkloads.ScrapeConfigs {
			require.Len(t, sc.Spec.MetricRelabelConfigs, 3, "scrapeConfig %s", sc.Name)
			assert.Equal(t, "keep", sc.Spec.MetricRelabelConfigs[0].Action)
			assert.Equal(t, config.ClusterIDMetricLabel, string(sc.Spec.MetricRelabelConfigs[0].SourceLabels[0]))
			assert.Equal(t, ".+", sc.Spec.MetricRelabelConfigs[0].Regex)
			assert.Equal(t, "keep", sc.Spec.MetricRelabelConfigs[1].Action)
			assert.Equal(t, config.ManagementClusterIDMetricLabel, string(sc.Spec.MetricRelabelConfigs[1].SourceLabels[0]))
			assert.Equal(t, testSpokeID, sc.Spec.MetricRelabelConfigs[1].Regex)
			assert.Equal(t, "replace", sc.Spec.MetricRelabelConfigs[2].Action)
			assert.Equal(t, config.HCPSourceMetricLabel, sc.Spec.MetricRelabelConfigs[2].TargetLabel)
			require.NotNil(t, sc.Spec.MetricRelabelConfigs[2].Replacement)
			assert.Equal(t, "true", *sc.Spec.MetricRelabelConfigs[2].Replacement)
		}
		assert.Empty(t, etcdSC.Spec.MetricRelabelConfigs, "input scrapeConfig must not be mutated")
		assert.Empty(t, apiserverSC.Spec.MetricRelabelConfigs, "input scrapeConfig must not be mutated")
	})

	t.Run("escapes regex metacharacters in the cluster ID", func(t *testing.T) {
		t.Parallel()

		o := &OptionsBuilder{Logger: logr.Discard()}
		opts := &Options{}
		o.buildHypershiftResources(opts, "a.b", []client.Object{
			newScrapeConfig("etcd-sc", config.EtcdHcpUserWorkloadPrometheusMatchLabels),
		})

		require.Len(t, opts.UserWorkloads.ScrapeConfigs, 1)
		assert.Equal(t, `a\.b`, opts.UserWorkloads.ScrapeConfigs[0].Spec.MetricRelabelConfigs[1].Regex)
	})

	t.Run("delivers HCP rules when no HCP scrapeConfigs exist", func(t *testing.T) {
		t.Parallel()

		configResources := []client.Object{
			newScrapeConfig("uwl-sc", config.UserWorkloadPrometheusMatchLabels),
			newRule("etcd-rule", config.EtcdHcpUserWorkloadPrometheusMatchLabels),
			newRule("uwl-rule", config.UserWorkloadPrometheusMatchLabels), // unrelated, must be ignored
		}

		o := &OptionsBuilder{Logger: logr.Discard()}
		opts := &Options{}
		o.buildHypershiftResources(opts, testSpokeID, configResources)

		assert.Empty(t, opts.UserWorkloads.ScrapeConfigs)
		require.Len(t, opts.UserWorkloads.Rules, 1)
		assert.Equal(t, "etcd-rule", opts.UserWorkloads.Rules[0].Name)
	})

	t.Run("skips HCP scrapeConfigs but delivers HCP rules when the cluster ID is unknown", func(t *testing.T) {
		t.Parallel()

		configResources := []client.Object{
			newScrapeConfig("etcd-sc", config.EtcdHcpUserWorkloadPrometheusMatchLabels),
			newRule("etcd-rule", config.EtcdHcpUserWorkloadPrometheusMatchLabels),
		}

		o := &OptionsBuilder{Logger: logr.Discard()}
		opts := &Options{}
		o.buildHypershiftResources(opts, "", configResources)

		assert.Empty(t, opts.UserWorkloads.ScrapeConfigs)
		require.Len(t, opts.UserWorkloads.Rules, 1)
		assert.Equal(t, "etcd-rule", opts.UserWorkloads.Rules[0].Name)
	})
}

func TestDropHCPSourceLabel(t *testing.T) {
	t.Parallel()

	assert.Nil(t, dropHCPSourceLabel(nil))

	input := &cooprometheusv1alpha1.ScrapeConfig{Name: "uwl-sc"}
	res := dropHCPSourceLabel([]*cooprometheusv1alpha1.ScrapeConfig{input})

	require.Len(t, res, 1)
	require.Len(t, res[0].Spec.MetricRelabelConfigs, 1)
	assert.Equal(t, "labeldrop", res[0].Spec.MetricRelabelConfigs[0].Action)
	assert.Equal(t, config.HCPSourceMetricLabel, res[0].Spec.MetricRelabelConfigs[0].Regex)
	assert.Empty(t, input.Spec.MetricRelabelConfigs, "input scrapeConfig must not be mutated")
}

// TestHCPRelabelingPipeline evaluates the generated relabel configs with the Prometheus relabeling
// engine, chaining the scrapeConfig metric relabeling with the agent's remote write relabeling.
func TestHCPRelabelingPipeline(t *testing.T) {
	t.Parallel()

	o := &OptionsBuilder{Logger: logr.Discard()}
	opts := &Options{}
	o.buildHypershiftResources(opts, testSpokeID, []client.Object{
		&cooprometheusv1alpha1.ScrapeConfig{Name: "etcd-sc", Labels: config.EtcdHcpUserWorkloadPrometheusMatchLabels},
	})
	require.Len(t, opts.UserWorkloads.ScrapeConfigs, 1)
	hcpMetricRelabels := opts.UserWorkloads.ScrapeConfigs[0].Spec.MetricRelabelConfigs

	uwlScrapeConfigs := dropHCPSourceLabel([]*cooprometheusv1alpha1.ScrapeConfig{{Name: "uwl-sc"}})
	uwlMetricRelabels := uwlScrapeConfigs[0].Spec.MetricRelabelConfigs

	uwlWriteRelabels := createWriteRelabelConfigs(testSpokeName, testSpokeID, true)
	platformWriteRelabels := createWriteRelabelConfigs(testSpokeName, testSpokeID, false)

	testCases := map[string]struct {
		metricRelabels []cooprometheusv1.RelabelConfig
		writeRelabels  []cooprometheusv1.RelabelConfig
		input          labels.Labels
		expectDropped  bool
		expect         labels.Labels
	}{
		"HCP series keeps the hosted cluster identity": {
			metricRelabels: hcpMetricRelabels,
			writeRelabels:  uwlWriteRelabels,
			input: labels.FromStrings(
				"__name__", "etcd_metric",
				config.ClusterNameMetricLabel, "hosted",
				config.ClusterIDMetricLabel, "hosted-id",
				config.ManagementClusterIDMetricLabel, testSpokeID,
			),
			expect: labels.FromStrings(
				"__name__", "etcd_metric",
				config.ClusterNameMetricLabel, "hosted",
				config.ClusterIDMetricLabel, "hosted-id",
				config.ManagementClusterIDMetricLabel, testSpokeID,
				config.ManagementClusterNameMetricLabel, testSpokeName,
			),
		},
		"HCP series managed by another cluster is dropped": {
			metricRelabels: hcpMetricRelabels,
			writeRelabels:  uwlWriteRelabels,
			input: labels.FromStrings(
				"__name__", "etcd_metric",
				config.ClusterIDMetricLabel, "hosted-id",
				config.ManagementClusterIDMetricLabel, "other-id",
			),
			expectDropped: true,
		},
		"HCP series without clusterID is dropped": {
			metricRelabels: hcpMetricRelabels,
			writeRelabels:  uwlWriteRelabels,
			input: labels.FromStrings(
				"__name__", "etcd_metric",
				config.ManagementClusterIDMetricLabel, testSpokeID,
			),
			expectDropped: true,
		},
		"UWL series gets this cluster's identity": {
			metricRelabels: uwlMetricRelabels,
			writeRelabels:  uwlWriteRelabels,
			input:          labels.FromStrings("__name__", "app_metric"),
			expect: labels.FromStrings(
				"__name__", "app_metric",
				config.ClusterNameMetricLabel, testSpokeName,
				config.ClusterIDMetricLabel, testSpokeID,
			),
		},
		"UWL series cannot spoof another cluster's identity": {
			metricRelabels: uwlMetricRelabels,
			writeRelabels:  uwlWriteRelabels,
			input: labels.FromStrings(
				"__name__", "app_metric",
				config.ClusterNameMetricLabel, "victim",
				config.ClusterIDMetricLabel, "victim-id",
			),
			expect: labels.FromStrings(
				"__name__", "app_metric",
				config.ClusterNameMetricLabel, testSpokeName,
				config.ClusterIDMetricLabel, testSpokeID,
			),
		},
		"UWL series cannot spoof the HCP marker": {
			metricRelabels: uwlMetricRelabels,
			writeRelabels:  uwlWriteRelabels,
			input: labels.FromStrings(
				"__name__", "app_metric",
				config.HCPSourceMetricLabel, "true",
				"__tmp_is_hcp", "true",
				config.ClusterNameMetricLabel, "victim",
				config.ClusterIDMetricLabel, "victim-id",
			),
			expect: labels.FromStrings(
				"__name__", "app_metric",
				config.ClusterNameMetricLabel, testSpokeName,
				config.ClusterIDMetricLabel, testSpokeID,
			),
		},
		"UWL write relabeling ignores a marker that is not exactly true": {
			writeRelabels: uwlWriteRelabels,
			input: labels.FromStrings(
				"__name__", "app_metric",
				config.HCPSourceMetricLabel, "truex",
				config.ClusterIDMetricLabel, "victim-id",
			),
			expect: labels.FromStrings(
				"__name__", "app_metric",
				config.ClusterNameMetricLabel, testSpokeName,
				config.ClusterIDMetricLabel, testSpokeID,
			),
		},
		"platform series gets this cluster's identity": {
			writeRelabels: platformWriteRelabels,
			input: labels.FromStrings(
				"__name__", "node_metric",
				config.ClusterIDMetricLabel, "victim-id",
			),
			expect: labels.FromStrings(
				"__name__", "node_metric",
				config.ClusterNameMetricLabel, testSpokeName,
				config.ClusterIDMetricLabel, testSpokeID,
			),
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			lb := labels.NewBuilder(tc.input)
			keep := relabel.ProcessBuilder(lb, toPrometheusRelabelConfigs(t, tc.metricRelabels)...)
			if keep {
				keep = relabel.ProcessBuilder(lb, toPrometheusRelabelConfigs(t, tc.writeRelabels)...)
			}

			if tc.expectDropped {
				assert.False(t, keep)
				return
			}
			require.True(t, keep)
			assert.Equal(t, tc.expect.String(), lb.Labels().String())
		})
	}
}

// toPrometheusRelabelConfigs converts prometheus-operator relabel configs to Prometheus ones,
// applying the same defaults as the operator when generating the Prometheus configuration.
func toPrometheusRelabelConfigs(t *testing.T, cfgs []cooprometheusv1.RelabelConfig) []*relabel.Config {
	t.Helper()

	ret := make([]*relabel.Config, 0, len(cfgs))
	for _, cfg := range cfgs {
		c := relabel.DefaultRelabelConfig
		c.NameValidationScheme = model.UTF8Validation
		for _, l := range cfg.SourceLabels {
			c.SourceLabels = append(c.SourceLabels, model.LabelName(l))
		}
		if cfg.Separator != nil {
			c.Separator = *cfg.Separator
		}
		if cfg.Regex != "" {
			re, err := relabel.NewRegexp(cfg.Regex)
			require.NoError(t, err)
			c.Regex = re
		}
		c.TargetLabel = cfg.TargetLabel
		if cfg.Replacement != nil {
			c.Replacement = *cfg.Replacement
		}
		if cfg.Action != "" {
			c.Action = relabel.Action(strings.ToLower(cfg.Action))
		}
		require.NoError(t, c.Validate(model.UTF8Validation))
		ret = append(ret, &c)
	}
	return ret
}
