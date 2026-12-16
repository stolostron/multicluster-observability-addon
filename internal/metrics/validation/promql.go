// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package validation

import (
	"fmt"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// promqlParser is safe for concurrent use: each Parse call allocates its own internal state.
var promqlParser = parser.NewParser(parser.Options{})

// ParseExpr parses and validates a PromQL expression.
func ParseExpr(expr string) (parser.Expr, error) {
	e, err := promqlParser.ParseExpr(expr)
	if err != nil {
		return nil, fmt.Errorf("failed to parse PromQL expression %q: %w", expr, err)
	}
	return e, nil
}

// ParseMetricSelector parses and validates a PromQL metric selector.
func ParseMetricSelector(sel string) ([]*labels.Matcher, error) {
	matchers, err := promqlParser.ParseMetricSelector(sel)
	if err != nil {
		return nil, fmt.Errorf("failed to parse metric selector %q: %w", sel, err)
	}
	return matchers, nil
}
