// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package os

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/process"
)

func TestMetricSnapshotPartialFailureAndRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &component{
		ctx: ctx, cancel: cancel, getTimeNowFunc: time.Now,
		getHostUptimeFunc:             func(context.Context) (uint64, error) { return 100, nil },
		countProcessesByStatusFunc:    func(context.Context) (map[string][]process.ProcessStatus, error) { return nil, nil },
		getFileHandlesFunc:            func() (uint64, uint64, error) { return 100, 0, nil },
		countRunningPIDsFunc:          func() (uint64, error) { return 10, nil },
		getUsageFunc:                  func() (uint64, error) { return 20, nil },
		getLimitFunc:                  func() (uint64, error) { return 1000, nil },
		checkFileHandlesSupportedFunc: func() bool { return true },
		checkFDLimitSupportedFunc:     func() bool { return true },
	}
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	c.Check()
	require.Equal(t, 11, countSnapshotMetrics(t))

	readHandles := c.getFileHandlesFunc
	c.getFileHandlesFunc = func() (uint64, uint64, error) { return 0, 0, errors.New("handles unavailable") }
	c.Check()
	require.Equal(t, 2, countSnapshotMetrics(t))
	require.Equal(t, 1, countSnapshotMetrics(t, "os_self_goroutines"))
	require.Equal(t, 1, countSnapshotMetrics(t, "os_zombie_processes"))
	require.Zero(t, countSnapshotMetrics(t, "os_allocated_file_handles", "os_limit"))
	c.getFileHandlesFunc = readHandles
	c.Check()
	require.Equal(t, 11, countSnapshotMetrics(t))

	c.getHostUptimeFunc = func(context.Context) (uint64, error) { return 0, errors.New("uptime unavailable") }
	c.Check()
	require.Equal(t, 1, countSnapshotMetrics(t))
	require.Equal(t, 1, countSnapshotMetrics(t, "os_self_goroutines"))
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
