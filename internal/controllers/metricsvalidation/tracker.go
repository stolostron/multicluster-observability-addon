// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package metricsvalidation

import (
	"sync"

	"github.com/stolostron/multicluster-observability-addon/internal/addon/metrics"
)

type validationState int

const (
	stateUnknown validationState = iota
	stateValid
	stateInvalid
)

// tracker remembers the last validation outcome of each configuration resource, to report
// transitions only and to maintain the validation gauge. It is in-memory: after a restart, every
// resource is evaluated again from the unknown state.
type tracker struct {
	mu     sync.Mutex
	states map[configKey]validationState
}

func newTracker() *tracker {
	return &tracker{states: make(map[configKey]validationState)}
}

// record stores the new outcome for key and returns the previous one.
func (t *tracker) record(key configKey, valid bool) validationState {
	state := stateInvalid
	if valid {
		state = stateValid
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	previous := t.states[key]
	t.states[key] = state
	if previous != state {
		t.updateGaugeLocked()
	}
	return previous
}

func (t *tracker) forget(key configKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.states[key]; !ok {
		return
	}
	delete(t.states, key)
	t.updateGaugeLocked()
}

// updateGaugeLocked recomputes the gauge from scratch: resetting drops the series whose count fell
// to zero (e.g. the last invalid resource got fixed). The caller must hold t.mu so that the reset
// and the following sets are not interleaved with another update.
func (t *tracker) updateGaugeLocked() {
	type gaugeKey struct{ group, resource, result string }
	counts := make(map[gaugeKey]int)
	for key, state := range t.states {
		result := "valid"
		if state == stateInvalid {
			result = "invalid"
		}
		counts[gaugeKey{key.gr.Group, key.gr.Resource, result}]++
	}

	metrics.ConfigValidationResources.Reset()
	for k, count := range counts {
		metrics.ConfigValidationResources.WithLabelValues(k.group, k.resource, k.result).Set(float64(count))
	}
}
