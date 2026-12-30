// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package registry

import (
	"context"
	"errors"
	"testing"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	pkgmetrics "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func resetMetricSamples(t *testing.T, name string) map[string]float64 {
	t.Helper()
	families, err := pkgmetrics.DefaultGatherer().Gather()
	require.NoError(t, err)
	samples := make(map[string]float64)
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			var gpu, field string
			for _, label := range metric.GetLabel() {
				switch label.GetName() {
				case "gpu":
					gpu = label.GetValue()
				case "field":
					field = label.GetValue()
				}
			}
			value := metric.GetGauge().GetValue()
			if metric.Counter != nil {
				value = metric.Counter.GetValue()
			}
			samples[gpu+"/"+field] = value
		}
	}
	return samples
}

func TestDCGMMetricsResetOnRetirementAndReconnect(t *testing.T) {
	c, raw, instance := healthOutputFixture(t, true)
	const gaugeName = "fleetint_dcgm_reset_gauge"
	const counterName = "fleetint_dcgm_reset_counter"
	const otherName = "fleetint_dcgm_reset_other"
	labels := []string{pkgmetrics.MetricComponentLabelKey, "gpu", "field"}
	owner := prometheus.Labels{pkgmetrics.MetricComponentLabelKey: raw.name}
	gauge := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: gaugeName, Help: "test"}, labels).MustCurryWith(owner)
	counter := pkgmetrics.NewSettableCounterVec(prometheus.CounterOpts{Name: counterName, Help: "test"}, labels).MustCurryWith(owner)
	other := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: otherName, Help: "test"}, []string{"gpu", "field"})
	require.NoError(t, pkgmetrics.RegisterForComponent(raw.name, gauge, counter))
	require.NoError(t, pkgmetrics.RegisterForComponent(raw.name+"-other", other))
	t.Cleanup(func() {
		for _, collector := range []prometheus.Collector{gauge, counter, other} {
			pkgmetrics.DefaultRegisterer().Unregister(collector)
		}
	})
	write := func(gpu, field string, value float64) {
		labels := prometheus.Labels{"gpu": gpu, "field": field}
		gauge.With(labels).Set(value)
		counter.With(labels).Set(value * 10)
	}
	raw.check = func() components.CheckResult {
		write("0", "temperature", 40)
		write("1", "temperature", 41)
		write("0", "memory", 42)
		return healthOutputHealthy()
	}
	other.WithLabelValues("other", "temperature").Set(7)
	require.Equal(t, apiv1.HealthStateTypeHealthy, raw.Check().HealthStateType())
	require.Equal(t, map[string]float64{"0/temperature": 40, "1/temperature": 41, "0/memory": 42}, resetMetricSamples(t, gaugeName))
	require.Equal(t, map[string]float64{"0/temperature": 400, "1/temperature": 410, "0/memory": 420}, resetMetricSamples(t, counterName))

	instance.transition(nvidiadcgm.ErrDCGMUnavailable)
	require.Empty(t, resetMetricSamples(t, gaugeName))
	require.Empty(t, resetMetricSamples(t, counterName))
	require.Equal(t, apiv1.HealthStateTypeDegraded, c.LastHealthStates()[0].Health)
	require.Equal(t, map[string]float64{"other/temperature": 7}, resetMetricSamples(t, otherName))

	// A late write can happen after retirement. Reconnect clears the vectors
	// again before publishing the replacement session.
	write("1", "temperature", 99)
	instance.transition(nil)
	require.Empty(t, resetMetricSamples(t, gaugeName))
	require.Empty(t, resetMetricSamples(t, counterName))

	raw.check = func() components.CheckResult {
		write("0", "temperature", 43)
		return healthOutputHealthy()
	}
	require.Equal(t, apiv1.HealthStateTypeHealthy, raw.Check().HealthStateType())
	require.Equal(t, map[string]float64{"0/temperature": 43}, resetMetricSamples(t, gaugeName), "disappeared GPU and field series must stay removed")
	require.Equal(t, map[string]float64{"0/temperature": 430}, resetMetricSamples(t, counterName))
	require.Equal(t, map[string]float64{"other/temperature": 7}, resetMetricSamples(t, otherName))
}

type startTrackingDCGMComponent struct {
	*healthOutputComponent
	starts int
	err    error
}

func (c *startTrackingDCGMComponent) Start() error {
	c.starts++
	return c.err
}

func TestDCGMMetricsPreserveComponentStart(t *testing.T) {
	failure := errors.New("component polling could not start")
	raw := &startTrackingDCGMComponent{
		healthOutputComponent: &healthOutputComponent{
			name: t.Name(), tags: []string{"dcgm"},
			check: func() components.CheckResult { return healthOutputHealthy() },
		},
		err: failure,
	}
	c, err := withDCGMOutput(func(*components.GPUdInstance) (components.Component, error) { return raw, nil })(
		&components.GPUdInstance{RootCtx: context.Background(), DCGMInstance: nvidiadcgm.NewNoOp()},
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	require.ErrorIs(t, c.Start(), failure)
	require.Equal(t, 1, raw.starts)
}
