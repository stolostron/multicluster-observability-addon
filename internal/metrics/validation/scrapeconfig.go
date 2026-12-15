// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package validation

import (
	"fmt"
	"strings"

	"github.com/prometheus/common/model"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
)

// ValidateScrapeConfigSpec performs syntactic validation of a ScrapeConfigSpec.
func ValidateScrapeConfigSpec(spec *cooprometheusv1alpha1.ScrapeConfigSpec) Result {
	if spec == nil {
		return Result{}
	}

	var issues []Issue

	// 1. ScrapeInterval and ScrapeTimeout
	var intervalDuration, timeoutDuration model.Duration
	var hasInterval, hasTimeout bool

	if spec.ScrapeInterval != nil && string(*spec.ScrapeInterval) != "" {
		d, err := model.ParseDuration(string(*spec.ScrapeInterval))
		if err != nil {
			issues = append(issues, Issue{
				FieldPath: "spec.scrapeInterval",
				Reason:    "InvalidDuration",
				Message:   fmt.Sprintf("failed to parse scrapeInterval %q: %v", string(*spec.ScrapeInterval), err),
			})
		} else {
			intervalDuration = d
			hasInterval = true
		}
	}

	if spec.ScrapeTimeout != nil && string(*spec.ScrapeTimeout) != "" {
		d, err := model.ParseDuration(string(*spec.ScrapeTimeout))
		if err != nil {
			issues = append(issues, Issue{
				FieldPath: "spec.scrapeTimeout",
				Reason:    "InvalidDuration",
				Message:   fmt.Sprintf("failed to parse scrapeTimeout %q: %v", string(*spec.ScrapeTimeout), err),
			})
		} else {
			timeoutDuration = d
			hasTimeout = true
		}
	}

	if hasInterval && hasTimeout && timeoutDuration > intervalDuration {
		issues = append(issues, Issue{
			FieldPath: "spec.scrapeTimeout",
			Reason:    "TimeoutExceedsInterval",
			Message:   fmt.Sprintf("scrapeTimeout %q (%v) must not be greater than scrapeInterval %q (%v)", string(*spec.ScrapeTimeout), timeoutDuration, string(*spec.ScrapeInterval), intervalDuration),
		})
	}

	validationScheme := model.LegacyValidation
	if spec.NameValidationScheme != nil && strings.ToLower(string(*spec.NameValidationScheme)) == "utf8" {
		validationScheme = model.UTF8Validation
	}

	// 2. Relabelings
	for i, rc := range spec.RelabelConfigs {
		fieldPath := fmt.Sprintf("spec.relabelings[%d]", i)
		cfg, err := ToRelabelConfig(rc)
		if err != nil {
			issues = append(issues, Issue{
				FieldPath: fieldPath + ".regex",
				Reason:    "InvalidRelabelRegex",
				Message:   err.Error(),
			})
			continue
		}
		if err := cfg.Validate(validationScheme); err != nil {
			issues = append(issues, Issue{
				FieldPath: fieldPath,
				Reason:    "InvalidRelabelConfig",
				Message:   err.Error(),
			})
		}
	}

	// 3. MetricRelabelings
	for i, rc := range spec.MetricRelabelConfigs {
		fieldPath := fmt.Sprintf("spec.metricRelabelings[%d]", i)
		cfg, err := ToRelabelConfig(rc)
		if err != nil {
			issues = append(issues, Issue{
				FieldPath: fieldPath + ".regex",
				Reason:    "InvalidRelabelRegex",
				Message:   err.Error(),
			})
			continue
		}
		if err := cfg.Validate(validationScheme); err != nil {
			issues = append(issues, Issue{
				FieldPath: fieldPath,
				Reason:    "InvalidRelabelConfig",
				Message:   err.Error(),
			})
		}
	}

	// 4. Params["match[]"]
	if spec.Params != nil {
		for i, matchStr := range spec.Params["match[]"] {
			if _, err := ParseMetricSelector(matchStr); err != nil {
				issues = append(issues, Issue{
					FieldPath: fmt.Sprintf("spec.params[\"match[]\"][%d]", i),
					Reason:    "InvalidMetricSelector",
					Message:   err.Error(),
				})
			}
		}
	}

	// 5. StaticConfigs
	for i, sc := range spec.StaticConfigs {
		for j, target := range sc.Targets {
			tStr := string(target)
			if tStr == "" || !model.LabelValue(tStr).IsValid() {
				issues = append(issues, Issue{
					FieldPath: fmt.Sprintf("spec.staticConfigs[%d].targets[%d]", i, j),
					Reason:    "InvalidTarget",
					Message:   fmt.Sprintf("invalid target %q", tStr),
				})
			}
		}
		for k, v := range sc.Labels {
			if !validationScheme.IsValidLabelName(k) {
				issues = append(issues, Issue{
					FieldPath: fmt.Sprintf("spec.staticConfigs[%d].labels.%s", i, k),
					Reason:    "InvalidLabelName",
					Message:   fmt.Sprintf("invalid label name %q", k),
				})
			}
			if !model.LabelValue(v).IsValid() {
				issues = append(issues, Issue{
					FieldPath: fmt.Sprintf("spec.staticConfigs[%d].labels.%s", i, k),
					Reason:    "InvalidLabelValue",
					Message:   fmt.Sprintf("invalid label value %q for label %q", v, k),
				})
			}
		}
	}

	return newResult(issues)
}
