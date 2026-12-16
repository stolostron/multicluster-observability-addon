// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package validation

import (
	"fmt"
	"strings"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/relabel"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
)

// ToRelabelConfig converts an operator RelabelConfig to Prometheus relabel.Config.
//
// Gotcha note: relabel.Config.Validate compares DefaultRelabelConfig.Regex, Separator,
// and Replacement by pointer or value identity. To prevent false positive errors on
// actions like labeldrop, labelkeep, dropequal, and keepequal, conversion must start
// from a value copy of relabel.DefaultRelabelConfig and only overwrite fields when
// explicitly set.
func ToRelabelConfig(rc cooprometheusv1.RelabelConfig) (relabel.Config, error) {
	cfg := relabel.DefaultRelabelConfig

	if rc.Action != "" {
		cfg.Action = relabel.Action(strings.ToLower(rc.Action))
	}

	if rc.Separator != nil {
		cfg.Separator = *rc.Separator
	}

	if rc.Replacement != nil {
		cfg.Replacement = *rc.Replacement
	}

	if rc.TargetLabel != "" {
		cfg.TargetLabel = rc.TargetLabel
	}

	if rc.Modulus != 0 {
		cfg.Modulus = rc.Modulus
	}

	if len(rc.SourceLabels) > 0 {
		cfg.SourceLabels = make(model.LabelNames, len(rc.SourceLabels))
		for i, sl := range rc.SourceLabels {
			cfg.SourceLabels[i] = model.LabelName(sl)
		}
	}

	if rc.Regex != "" {
		re, err := relabel.NewRegexp(rc.Regex)
		if err != nil {
			return cfg, fmt.Errorf("invalid regex %q: %w", rc.Regex, err)
		}
		cfg.Regex = re
	}

	return cfg, nil
}
