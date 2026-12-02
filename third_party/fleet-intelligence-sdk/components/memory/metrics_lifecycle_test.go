// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package memory

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/stretchr/testify/require"
)

func TestMetricSnapshotReadFailureAndRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &component{
		ctx: ctx, cancel: cancel, getTimeNowFunc: time.Now,
		getVirtualMemoryFunc: func(context.Context) (*mem.VirtualMemoryStat, error) {
			return &mem.VirtualMemoryStat{Total: 100, Available: 75, Used: 25, UsedPercent: 25, Free: 75}, nil
		},
	}
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	c.Check()
	require.Equal(t, 5, countSnapshotMetrics(t))

	c.getCurrentBPFJITBufferBytesFunc = func() (uint64, error) { return 0, errors.New("bpf unavailable") }
	c.Check()
	// A later optional read failing must retain the valid memory observation.
	require.Equal(t, 5, countSnapshotMetrics(t))
	readMemory := c.getVirtualMemoryFunc
	c.getVirtualMemoryFunc = func(context.Context) (*mem.VirtualMemoryStat, error) { return nil, errors.New("memory unavailable") }
	c.Check()
	require.Zero(t, countSnapshotMetrics(t))
	c.getVirtualMemoryFunc = readMemory
	c.getCurrentBPFJITBufferBytesFunc = nil
	c.Check()
	require.Equal(t, 5, countSnapshotMetrics(t))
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
