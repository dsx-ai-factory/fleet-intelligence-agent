// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// component_registry.go records ownership once for registration and session reset.
package metrics

import (
	"fmt"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// resettableCollector exposes the reset operation of component-owned metric vectors.
type resettableCollector interface {
	prometheus.Collector
	Reset()
}

// componentMetricRegistry groups vectors by their sole owning component.
type componentMetricRegistry struct {
	mu         sync.RWMutex
	collectors map[string][]resettableCollector
}

var defaultComponentMetrics = &componentMetricRegistry{collectors: make(map[string][]resettableCollector)}

// RegisterForComponent registers metric vectors and their reset ownership together.
// Each vector must belong exclusively to the named component because Reset clears
// its entire series set, including when the vector has curried labels.
func RegisterForComponent(component string, collectors ...prometheus.Collector) error {
	resetters := make([]resettableCollector, len(collectors))
	for i, collector := range collectors {
		resetter, ok := collector.(resettableCollector)
		if !ok {
			return fmt.Errorf("component %q metric %T does not support reset", component, collector)
		}
		resetters[i] = resetter
	}

	registered := make([]prometheus.Collector, 0, len(collectors))
	for _, collector := range collectors {
		if err := defaultRegisterer.Register(collector); err != nil {
			// Undo only this attempt. A duplicate error may refer to someone
			// else's existing collector, which must stay registered.
			for _, previous := range registered {
				defaultRegisterer.Unregister(previous)
			}
			return fmt.Errorf("component %q metric registration failed: %w", component, err)
		}
		registered = append(registered, collector)
	}
	defaultComponentMetrics.add(component, resetters)
	return nil
}

// ResetComponent removes all series owned by a retired component session.
func ResetComponent(component string) {
	defaultComponentMetrics.reset(component)
}

// add retains successful registrations under their explicit component owner.
func (r *componentMetricRegistry) add(component string, collectors []resettableCollector) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.collectors[component] = append(r.collectors[component], collectors...)
}

// reset takes a stable snapshot and calls collectors outside the registry lock.
func (r *componentMetricRegistry) reset(component string) {
	r.mu.RLock()
	collectors := append([]resettableCollector(nil), r.collectors[component]...)
	r.mu.RUnlock()
	for _, collector := range collectors {
		collector.Reset()
	}
}
