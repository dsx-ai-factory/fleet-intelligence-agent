// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metrics_test

import (
	"context"
	"math"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics/scraper"
)

func newSnapshotTestCollector(t *testing.T) (*prometheus.GaugeVec, *metrics.SettableConstMetricVec, *metrics.SnapshotCollector, *prometheus.Registry) {
	t.Helper()
	labels := []string{metrics.MetricComponentLabelKey, "device"}
	component := prometheus.Labels{metrics.MetricComponentLabelKey: "test-sensor"}
	gauge := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "sensor_temperature", Help: "Current sensor temperature."}, labels).MustCurryWith(component)
	counter := metrics.NewSettableCounterVec(prometheus.CounterOpts{Name: "sensor_events_total", Help: "Externally sampled event total."}, labels).MustCurryWith(component)
	snapshot := metrics.NewSnapshotCollector(gauge, counter)
	registry := prometheus.NewRegistry()
	registry.MustRegister(snapshot)
	return gauge, counter, snapshot, registry
}

func snapshotSamples(t *testing.T, registry *prometheus.Registry) map[string]map[string]float64 {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	result := make(map[string]map[string]float64)
	for _, family := range families {
		values := make(map[string]float64)
		for _, sample := range family.Metric {
			var device string
			for _, label := range sample.Label {
				if label.GetName() == "device" {
					device = label.GetValue()
				}
				if label.GetName() == metrics.MetricComponentLabelKey {
					require.Equal(t, "test-sensor", label.GetValue())
				}
			}
			if sample.Gauge != nil {
				require.Equal(t, dto.MetricType_GAUGE, family.GetType())
				values[device] = sample.Gauge.GetValue()
			} else {
				require.Equal(t, dto.MetricType_COUNTER, family.GetType())
				values[device] = sample.GetCounter().GetValue()
			}
		}
		result[family.GetName()] = values
	}
	return result
}

func TestSnapshotCollectorReplacesCompletedSamples(t *testing.T) {
	t.Parallel()
	gauge, counter, snapshot, registry := newSnapshotTestCollector(t)
	finish := snapshot.Begin(context.Background())
	gauge.WithLabelValues("old").Set(42)
	counter.With(prometheus.Labels{"device": "old"}).Set(91)
	finish()
	finish() // Deferred cleanup is idempotent.
	old := map[string]map[string]float64{
		"sensor_temperature":  {"old": 42},
		"sensor_events_total": {"old": 91},
	}
	require.Equal(t, old, snapshotSamples(t, registry))

	finish = snapshot.Begin(context.Background())
	gauge.WithLabelValues("new").Set(43)
	// Resetting and changing staging samples does not mutate the published set.
	require.Equal(t, old, snapshotSamples(t, registry))
	finish()
	require.Equal(t, map[string]map[string]float64{"sensor_temperature": {"new": 43}}, snapshotSamples(t, registry))

	finish = snapshot.Begin(context.Background())
	finish() // Confirmed absence or a failed collection publishes no old values.
	require.Empty(t, snapshotSamples(t, registry))
	finish = snapshot.Begin(context.Background())
	gauge.WithLabelValues("old").Set(44)
	counter.With(prometheus.Labels{"device": "old"}).Set(0) // Hardware reset: retain the actual absolute value.
	finish()
	require.Equal(t, map[string]map[string]float64{
		"sensor_temperature":  {"old": 44},
		"sensor_events_total": {"old": 0},
	}, snapshotSamples(t, registry))
}

func TestSnapshotCollectorClearInvalidatesInFlightCollection(t *testing.T) {
	t.Parallel()
	gauge, _, snapshot, registry := newSnapshotTestCollector(t)
	finish := snapshot.Begin(context.Background())
	gauge.WithLabelValues("old").Set(1)
	finish()
	finish = snapshot.Begin(context.Background())
	gauge.WithLabelValues("new").Set(2)
	snapshot.Clear()
	snapshot.Clear()
	require.Empty(t, snapshotSamples(t, registry))
	finish()
	require.Empty(t, snapshotSamples(t, registry))

	// A new session can publish after the old in-flight session was invalidated.
	finish = snapshot.Begin(context.Background())
	gauge.WithLabelValues("recovered").Set(3)
	finish()
	require.Equal(t, map[string]map[string]float64{"sensor_temperature": {"recovered": 3}}, snapshotSamples(t, registry))
}

func TestSnapshotCollectorCanceledCollectionStopsExporting(t *testing.T) {
	t.Parallel()
	gauge, _, snapshot, registry := newSnapshotTestCollector(t)
	finish := snapshot.Begin(nil)
	gauge.WithLabelValues("old").Set(1)
	finish()
	ctx, cancel := context.WithCancel(context.Background())
	finish = snapshot.Begin(ctx)
	gauge.WithLabelValues("new").Set(2)
	cancel()
	finish()
	require.Empty(t, snapshotSamples(t, registry))
}

func TestSnapshotCollectorOmitsInvalidNumericSamples(t *testing.T) {
	t.Parallel()
	gauge, counter, snapshot, registry := newSnapshotTestCollector(t)
	finish := snapshot.Begin(context.Background())
	gauge.WithLabelValues("zero").Set(0)
	gauge.WithLabelValues("cold").Set(-10)
	gauge.WithLabelValues("nan").Set(math.NaN())
	gauge.WithLabelValues("infinite").Set(math.Inf(1))
	counter.With(prometheus.Labels{"device": "zero"}).Set(0)
	counter.With(prometheus.Labels{"device": "negative"}).Set(-1)
	counter.With(prometheus.Labels{"device": "infinite"}).Set(math.Inf(-1))
	finish()
	require.Equal(t, map[string]map[string]float64{
		"sensor_temperature":  {"zero": 0, "cold": -10},
		"sensor_events_total": {"zero": 0},
	}, snapshotSamples(t, registry))
}

func TestSnapshotCollectorConcurrentScrapesSeeCompleteSnapshots(t *testing.T) {
	t.Parallel()
	gauge, counter, snapshot, registry := newSnapshotTestCollector(t)
	publish := func(value float64) {
		finish := snapshot.Begin(context.Background())
		gauge.WithLabelValues("gpu").Set(value)
		counter.With(prometheus.Labels{"device": "gpu"}).Set(value)
		finish()
	}
	publish(1)
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 2; i <= 100; i++ {
			publish(float64(i))
		}
	})
	for range 100 {
		samples := snapshotSamples(t, registry)
		require.Len(t, samples, 2)
		require.Equal(t, samples["sensor_temperature"]["gpu"], samples["sensor_events_total"]["gpu"])
	}
	wg.Wait()
}

func TestSnapshotCollectorRetiresSamplesThroughScraper(t *testing.T) {
	t.Parallel()
	gauge, _, snapshot, registry := newSnapshotTestCollector(t)
	promScraper, err := scraper.NewPrometheusScraper(registry)
	require.NoError(t, err)
	finish := snapshot.Begin(context.Background())
	gauge.WithLabelValues("old").Set(1)
	finish()
	samples, err := promScraper.Scrape(context.Background())
	require.NoError(t, err)
	require.Len(t, samples, 1)
	require.Equal(t, "old", samples[0].Labels["device"])
	finish = snapshot.Begin(context.Background())
	gauge.WithLabelValues("new").Set(2)
	finish()
	samples, err = promScraper.Scrape(context.Background())
	require.NoError(t, err)
	require.Len(t, samples, 1)
	require.Equal(t, "new", samples[0].Labels["device"])
	finish = snapshot.Begin(context.Background())
	finish()
	samples, err = promScraper.Scrape(context.Background())
	require.NoError(t, err)
	require.Empty(t, samples)
}
