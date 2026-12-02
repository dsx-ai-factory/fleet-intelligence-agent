// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package disk

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	pkgdisk "github.com/NVIDIA/fleet-intelligence-sdk/pkg/disk"
	pkgnfschecker "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nfs-checker"
)

func TestMetricSnapshotRemovesVanishedAndInvalidMounts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	parts := pkgdisk.Partitions{
		{MountPoint: "/first", Usage: &pkgdisk.Usage{TotalBytes: 100, FreeBytes: 75, UsedBytes: 25}},
		{MountPoint: "/second", Usage: &pkgdisk.Usage{TotalBytes: 200, FreeBytes: 150, UsedBytes: 50}},
	}
	c := &component{
		ctx: ctx, cancel: cancel, getTimeNowFunc: time.Now,
		mountPointsToTrackUsage: map[string]struct{}{"/first": {}, "/second": {}},
		getLocalPartitionsFunc:  func(context.Context) (pkgdisk.Partitions, error) { return parts, nil },
		getGroupConfigsFunc:     func() pkgnfschecker.Configs { return nil },
		statWithTimeoutFunc:     func(context.Context, string) (os.FileInfo, error) { return nil, os.ErrNotExist },
	}
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	c.Check()
	require.Equal(t, 6, countSnapshotMetrics(t))
	parts = parts[1:]
	c.Check()
	require.Equal(t, 3, countSnapshotMetrics(t))
	usage := parts[0].Usage
	parts[0].Usage = nil
	c.Check()
	require.Zero(t, countSnapshotMetrics(t))
	parts[0].Usage = usage
	c.Check()
	require.Equal(t, 3, countSnapshotMetrics(t))
	c.getLocalPartitionsFunc = func(context.Context) (pkgdisk.Partitions, error) { return nil, errors.New("partitions unavailable") }
	c.Check()
	require.Zero(t, countSnapshotMetrics(t))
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
