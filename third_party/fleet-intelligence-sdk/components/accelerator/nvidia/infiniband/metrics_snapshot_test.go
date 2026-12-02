// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package infiniband

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	infinibandclass "github.com/NVIDIA/fleet-intelligence-sdk/components/accelerator/nvidia/infiniband/class"
	"github.com/NVIDIA/fleet-intelligence-sdk/components/accelerator/nvidia/infiniband/types"
	pkgmetrics "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics"
)

func TestMetricSnapshotRemovesUnavailablePorts(t *testing.T) {
	// These checks use the component's package-global metrics. Keep them before
	// parallel component tests so each assertion observes only this component.
	registry := newIBMetricSnapshotRegistry(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	devices := infinibandclass.Devices{{
		Name: "mlx5_0",
		Ports: []infinibandclass.Port{
			ibMetricPort("1", 1, 7),
			ibMetricPort("2", 2, 11),
		},
	}}
	c := newIBMetricSnapshotComponent(ctx, cancel, func(map[string]struct{}) (infinibandclass.Devices, error) {
		return devices, nil
	})

	require.NoError(t, c.Check().(*checkResult).err)
	require.Equal(t, map[string]float64{"mlx5_0_1": 7, "mlx5_0_2": 11}, gatherIBMetricSnapshot(t, registry))

	devices[0].Ports = []infinibandclass.Port{ibMetricPort("1", 1, 8)}
	require.NoError(t, c.Check().(*checkResult).err)
	require.Equal(t, map[string]float64{"mlx5_0_1": 8}, gatherIBMetricSnapshot(t, registry))

	devices[0].Ports[0].Counters.LinkDowned = nil
	require.NoError(t, c.Check().(*checkResult).err)
	require.Empty(t, gatherIBMetricSnapshot(t, registry))

	// A hardware counter can reset between checks. Preserve the absolute value
	// and the counter wire type when a port starts providing data again.
	devices[0].Ports[0] = ibMetricPort("1", 1, 2)
	require.NoError(t, c.Check().(*checkResult).err)
	require.Equal(t, map[string]float64{"mlx5_0_1": 2}, gatherIBMetricSnapshot(t, registry))

	devices = nil
	require.NoError(t, c.Check().(*checkResult).err)
	require.Empty(t, gatherIBMetricSnapshot(t, registry))
}

func TestMetricSnapshotClearsReadFailuresAndDisabledChecks(t *testing.T) {
	registry := newIBMetricSnapshotRegistry(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	devices := infinibandclass.Devices{{Name: "mlx5_0", Ports: []infinibandclass.Port{ibMetricPort("1", 1, 4)}}}
	var readErr error
	c := newIBMetricSnapshotComponent(ctx, cancel, func(map[string]struct{}) (infinibandclass.Devices, error) {
		return devices, readErr
	})
	check := func() {
		t.Helper()
		require.NoError(t, c.Check().(*checkResult).err)
		require.Equal(t, map[string]float64{"mlx5_0_1": 4}, gatherIBMetricSnapshot(t, registry))
	}
	check()

	readErr = errors.New("cannot read class devices")
	require.ErrorIs(t, c.Check().(*checkResult).err, readErr)
	require.Empty(t, gatherIBMetricSnapshot(t, registry))
	readErr = nil
	check()

	c.getThresholdsFunc = func() types.ExpectedPortStates { return types.ExpectedPortStates{} }
	require.NoError(t, c.Check().(*checkResult).err)
	require.Empty(t, gatherIBMetricSnapshot(t, registry))
	c.getThresholdsFunc = ibMetricThresholds
	check()

	c.gpuProvider = nil
	require.NoError(t, c.Check().(*checkResult).err)
	require.Empty(t, gatherIBMetricSnapshot(t, registry))
}

func TestMetricSnapshotClosePreventsInflightPublication(t *testing.T) {
	registry := newIBMetricSnapshotRegistry(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newIBMetricSnapshotComponent(ctx, cancel, func(map[string]struct{}) (infinibandclass.Devices, error) {
		return infinibandclass.Devices{{Name: "mlx5_0", Ports: []infinibandclass.Port{ibMetricPort("1", 1, 3)}}}, nil
	})
	require.NoError(t, c.Check().(*checkResult).err)
	want := map[string]float64{"mlx5_0_1": 3}
	require.Equal(t, want, gatherIBMetricSnapshot(t, registry))

	started := make(chan struct{})
	release := make(chan struct{})
	releaseCheck := sync.OnceFunc(func() { close(release) })
	c.getClassDevicesFunc = func(map[string]struct{}) (infinibandclass.Devices, error) {
		close(started)
		<-release
		return infinibandclass.Devices{{Name: "mlx5_1", Ports: []infinibandclass.Port{ibMetricPort("1", 1, 9)}}}, nil
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		releaseCheck()
		<-done
	})
	go func() {
		defer close(done)
		c.Check()
	}()
	<-started
	// Readers see the previous complete check while its replacement is built.
	require.Equal(t, want, gatherIBMetricSnapshot(t, registry))
	require.NoError(t, c.Close())
	require.NoError(t, c.Close())
	require.Empty(t, gatherIBMetricSnapshot(t, registry))
	releaseCheck()
	<-done
	require.Empty(t, gatherIBMetricSnapshot(t, registry))
}

func newIBMetricSnapshotRegistry(t *testing.T) *prometheus.Registry {
	t.Helper()
	metricSnapshot.Clear()
	t.Cleanup(metricSnapshot.Clear)
	registry := prometheus.NewRegistry()
	registry.MustRegister(metricSnapshot)
	return registry
}

func newIBMetricSnapshotComponent(ctx context.Context, cancel context.CancelFunc, readDevices func(map[string]struct{}) (infinibandclass.Devices, error)) *component {
	return &component{
		ctx:                 ctx,
		cancel:              cancel,
		gpuProvider:         &mockGPUProvider{exists: true, productName: "Test GPU"},
		getTimeNowFunc:      time.Now,
		getThresholdsFunc:   ibMetricThresholds,
		getClassDevicesFunc: readDevices,
	}
}

func ibMetricThresholds() types.ExpectedPortStates {
	return types.ExpectedPortStates{AtLeastPorts: 1, AtLeastRate: 100}
}

func ibMetricPort(name string, number uint, downed uint64) infinibandclass.Port {
	return infinibandclass.Port{
		Name:      name,
		Port:      number,
		LinkLayer: "InfiniBand",
		State:     "ACTIVE",
		PhysState: "LinkUp",
		RateGBSec: 400,
		Counters:  infinibandclass.Counters{LinkDowned: &downed},
	}
}

func gatherIBMetricSnapshot(t *testing.T, registry *prometheus.Registry) map[string]float64 {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	values := make(map[string]float64)
	for _, family := range families {
		require.Equal(t, "accelerator_nvidia_infiniband_link_downed", family.GetName())
		require.Equal(t, dto.MetricType_COUNTER, family.GetType())
		for _, metric := range family.GetMetric() {
			labels := make(map[string]string)
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			require.Len(t, labels, 2)
			require.Equal(t, Name, labels[pkgmetrics.MetricComponentLabelKey])
			require.NotEmpty(t, labels["device_port"])
			values[labels["device_port"]] = metric.GetCounter().GetValue()
		}
	}
	return values
}
