// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cpu

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/stretchr/testify/require"
)

func TestMetricSnapshotPartialFailureAndRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &component{
		ctx: ctx, cancel: cancel,
		getTimeStatFunc:     func(context.Context) (cpu.TimesStat, error) { return cpu.TimesStat{}, nil },
		getUsedPctFunc:      func(context.Context) (float64, error) { return 25, nil },
		getPrevTimeStatFunc: func() *cpu.TimesStat { return nil },
		setPrevTimeStatFunc: func(cpu.TimesStat) {},
		getLoadAvgStatFunc: func(context.Context) (*load.AvgStat, error) {
			return &load.AvgStat{Load1: 1, Load5: 2, Load15: 3}, nil
		},
	}
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	c.Check()
	require.Equal(t, 4, countSnapshotMetrics(t))

	readLoad := c.getLoadAvgStatFunc
	c.getLoadAvgStatFunc = func(context.Context) (*load.AvgStat, error) { return nil, errors.New("load unavailable") }
	c.Check()
	require.Equal(t, 1, countSnapshotMetrics(t))
	require.Equal(t, 1, countSnapshotMetrics(t, "cpu_used_percent"))

	c.getLoadAvgStatFunc = readLoad
	c.Check()
	require.Equal(t, 4, countSnapshotMetrics(t))
	readTimes := c.getTimeStatFunc
	c.getTimeStatFunc = func(context.Context) (cpu.TimesStat, error) { return cpu.TimesStat{}, errors.New("cpu unavailable") }
	c.Check()
	require.Zero(t, countSnapshotMetrics(t))
	c.getTimeStatFunc = readTimes
	c.Check()
	require.Equal(t, 4, countSnapshotMetrics(t))
	require.NoError(t, c.Close())
	require.Zero(t, countSnapshotMetrics(t))
}

func countSnapshotMetrics(t *testing.T, names ...string) int {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(metricSnapshot)
	families, err := registry.Gather()
	require.NoError(t, err)
	count := 0
	for _, family := range families {
		if len(names) == 0 {
			count += len(family.Metric)
			continue
		}
		for _, name := range names {
			if family.GetName() == name {
				count += len(family.Metric)
				break
			}
		}
	}
	return count
}
