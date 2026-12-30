// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// component_registry_test.go verifies reset ownership and fresh publication.
package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// TestResetComponentOnlyClearsOwnedMetrics exercises the public registration contract.
func TestResetComponentOnlyClearsOwnedMetrics(t *testing.T) {
	const component = "component-reset-test"
	owned := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "component_reset_owned", Help: "test"}, []string{MetricComponentLabelKey, "gpu"}).MustCurryWith(prometheus.Labels{MetricComponentLabelKey: component})
	other := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "component_reset_other", Help: "test"}, []string{"gpu"})
	require.NoError(t, RegisterForComponent(component, owned))
	MustRegister(other)
	t.Cleanup(func() {
		defaultRegisterer.Unregister(owned)
		defaultRegisterer.Unregister(other)
		defaultComponentMetrics.mu.Lock()
		delete(defaultComponentMetrics.collectors, component)
		defaultComponentMetrics.mu.Unlock()
	})
	owned.WithLabelValues("0").Set(42)
	other.WithLabelValues("0").Set(7)
	ResetComponent(component)
	ResetComponent(component)
	families, err := defaultRegistry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		require.NotEqual(t, "component_reset_owned", family.GetName())
	}
	owned.WithLabelValues("0").Set(43)
	families, err = defaultRegistry.Gather()
	require.NoError(t, err)
	values := make(map[string]float64)
	for _, family := range families {
		if family.GetName() == "component_reset_owned" || family.GetName() == "component_reset_other" {
			values[family.GetName()] = family.Metric[0].Gauge.GetValue()
		}
	}
	require.Equal(t, map[string]float64{"component_reset_owned": 43, "component_reset_other": 7}, values)
}

// TestComponentResetSupportsSettableCounters prevents leaving absolute counters stale.
func TestComponentResetSupportsSettableCounters(t *testing.T) {
	registry, component := componentRegistrationFixture(t)
	counter := NewSettableCounterVec(prometheus.CounterOpts{Name: "component_reset_counter", Help: "test"}, []string{"gpu"})
	require.NoError(t, RegisterForComponent(component, counter))
	counter.With(prometheus.Labels{"gpu": "0"}).Set(10)
	ResetComponent(component)
	families, err := registry.Gather()
	require.NoError(t, err)
	require.Empty(t, families)
}

func componentRegistrationFixture(t *testing.T) (*prometheus.Registry, string) {
	t.Helper()
	registry := prometheus.NewRegistry()
	previous := defaultRegisterer
	defaultRegisterer = registry
	component := t.Name()
	t.Cleanup(func() {
		defaultRegisterer = previous
		defaultComponentMetrics.mu.Lock()
		delete(defaultComponentMetrics.collectors, component)
		defaultComponentMetrics.mu.Unlock()
	})
	return registry, component
}

func componentRegistrationValues(t *testing.T, registry *prometheus.Registry) map[string]float64 {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	values := make(map[string]float64, len(families))
	for _, family := range families {
		values[family.GetName()] = family.Metric[0].GetGauge().GetValue()
	}
	return values
}

func TestComponentRegistrationRejectsUnsupportedResetBeforeRegistering(t *testing.T) {
	registry, component := componentRegistrationFixture(t)
	owned := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "component_registration_owned", Help: "test"}, []string{"gpu"})
	owned.WithLabelValues("0").Set(42)
	unsupported := prometheus.NewGauge(prometheus.GaugeOpts{Name: "component_registration_fixed", Help: "test"})

	err := RegisterForComponent(component, owned, unsupported)
	require.ErrorContains(t, err, component)
	require.ErrorContains(t, err, "does not support reset")
	require.Empty(t, componentRegistrationValues(t, registry), "validation must finish before any registration")

	// A failed batch must not gain reset ownership or clear its caller's data.
	ResetComponent(component)
	require.NoError(t, registry.Register(owned))
	require.Equal(t, map[string]float64{"component_registration_owned": 42}, componentRegistrationValues(t, registry))
}

func TestComponentRegistrationRollsBackOnlyItsOwnCollectors(t *testing.T) {
	for _, failure := range []string{"foreign_after_fresh", "foreign_first", "duplicate_in_batch"} {
		t.Run(failure, func(t *testing.T) {
			registry, component := componentRegistrationFixture(t)
			fresh := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "component_registration_fresh", Help: "test"}, []string{"gpu"})
			fresh.WithLabelValues("0").Set(42)
			var batch []prometheus.Collector
			var existing prometheus.Collector = fresh
			expected := make(map[string]float64)
			if failure == "duplicate_in_batch" {
				batch = []prometheus.Collector{fresh, fresh}
			} else {
				foreign := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "component_registration_conflict", Help: "test"}, []string{"gpu"})
				foreign.WithLabelValues("0").Set(7)
				require.NoError(t, registry.Register(foreign))
				existing = foreign
				expected["component_registration_conflict"] = 7
				duplicate := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "component_registration_conflict", Help: "test"}, []string{"gpu"})
				batch = []prometheus.Collector{fresh, duplicate}
				if failure == "foreign_first" {
					batch = []prometheus.Collector{duplicate, fresh}
				}
			}

			err := RegisterForComponent(component, batch...)
			require.ErrorContains(t, err, component)
			var duplicate prometheus.AlreadyRegisteredError
			require.ErrorAs(t, err, &duplicate)
			require.Same(t, existing, duplicate.ExistingCollector)
			require.Equal(t, expected, componentRegistrationValues(t, registry))

			// Reset must leave both the foreign collector and the failed batch's
			// in-memory samples alone. Retrying the same schema can then succeed.
			ResetComponent(component)
			require.NoError(t, RegisterForComponent(component, fresh))
			expected["component_registration_fresh"] = 42
			require.Equal(t, expected, componentRegistrationValues(t, registry))
			ResetComponent(component)
			delete(expected, "component_registration_fresh")
			require.Equal(t, expected, componentRegistrationValues(t, registry))
		})
	}
}
