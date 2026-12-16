// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package validation

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Issue describes a specific validation problem in a configuration resource.
type Issue struct {
	FieldPath string
	Reason    string
	Message   string
}

// Result holds the aggregated outcome of validating a configuration resource.
type Result struct {
	Issues []Issue
}

// Valid returns true if no validation issues were detected.
func (r Result) Valid() bool {
	return len(r.Issues) == 0
}

// Reason returns a single machine-readable reason code representing the result.
func (r Result) Reason() string {
	if len(r.Issues) == 0 {
		return "AllConfigurationsValid"
	}
	return r.Issues[0].Reason
}

// Message formats the issues into a semicolon-separated string, truncating with (+N more)
// if the length exceeds maxLen (when maxLen > 0).
func (r Result) Message(maxLen int) string {
	if len(r.Issues) == 0 {
		return "Configuration is valid"
	}

	formatted := make([]string, len(r.Issues))
	for i, iss := range r.Issues {
		formatted[i] = fmt.Sprintf("%s: %s", iss.FieldPath, iss.Message)
	}

	full := strings.Join(formatted, "; ")
	if maxLen <= 0 || len(full) <= maxLen {
		return full
	}

	var b strings.Builder
	for i, s := range formatted {
		suffix := fmt.Sprintf(" (+%d more)", len(formatted)-i)
		sep := ""
		if b.Len() > 0 {
			sep = "; "
		}

		if b.Len()+len(sep)+len(s)+len(suffix) <= maxLen {
			b.WriteString(sep)
			b.WriteString(s)
		} else {
			if b.Len() == 0 {
				available := maxLen - len(suffix)
				if available > 3 {
					b.WriteString(s[:available-3] + "...")
				} else if available > 0 {
					b.WriteString(s[:available])
				}
			}
			b.WriteString(suffix)
			return b.String()
		}
	}

	return b.String()
}

// newResult constructs a Result with issues sorted by FieldPath, Reason, and Message.
func newResult(issues []Issue) Result {
	if len(issues) == 0 {
		return Result{}
	}
	slices.SortFunc(issues, func(a, b Issue) int {
		if c := cmp.Compare(a.FieldPath, b.FieldPath); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Reason, b.Reason); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
	return Result{Issues: issues}
}

// Merge combines the issues of several results into one.
func Merge(results ...Result) Result {
	var issues []Issue
	for _, r := range results {
		issues = append(issues, r.Issues...)
	}
	return newResult(issues)
}
