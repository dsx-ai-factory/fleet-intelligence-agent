// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package disk

import (
	"context"
	"errors"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	gopsutildisk "github.com/shirou/gopsutil/v4/disk"
	"github.com/stretchr/testify/require"
)

func newPartitionMetricsTestCollector(t *testing.T, mounts []gopsutildisk.PartitionStat) (partitionCollector, *prometheus.Registry) {
	t.Helper()
	metrics := newPartitionUsageMetrics()
	registry := prometheus.NewRegistry()
	registry.MustRegister(metrics.gauge)
	return partitionCollector{
		list: func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
			return mounts, nil
		},
		stat: func(context.Context, string) (os.FileInfo, error) {
			return nil, nil
		},
		usage: func(context.Context, string) (*Usage, error) {
			return &Usage{TotalBytes: 100, FreeBytes: 75, UsedBytes: 25}, nil
		},
		metrics: metrics,
	}, registry
}

func requireUsageMetricMounts(t *testing.T, registry *prometheus.Registry, mounts ...string) {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	var got []string
	for _, family := range families {
		require.Equal(t, "disk_get_usage_seconds", family.GetName())
		require.Equal(t, "tracks the time taken to get disk usage", family.GetHelp())
		require.Equal(t, "GAUGE", family.GetType().String())
		for _, metric := range family.Metric {
			require.NotNil(t, metric.Gauge)
			require.GreaterOrEqual(t, metric.GetGauge().GetValue(), float64(0))
			labels := make(map[string]string, len(metric.Label))
			for _, label := range metric.Label {
				labels[label.GetName()] = label.GetValue()
			}
			require.Equal(t, "disk", labels["gpud_component"])
			require.Len(t, labels, 2)
			got = append(got, labels["mount_point"])
		}
	}
	require.ElementsMatch(t, mounts, got)
}

func TestGetPartitionsUsageMetricsRemoveVanishedMounts(t *testing.T) {
	t.Parallel()
	collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{
		{Mountpoint: "/", Fstype: "ext4"},
		{Mountpoint: "/scratch/job-1", Fstype: "ext4"},
	})
	_, err := collector.getPartitions(context.Background())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/", "/scratch/job-1")

	collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
		return []gopsutildisk.PartitionStat{
			{Mountpoint: "/", Fstype: "ext4"},
			{Mountpoint: "/scratch/job-2", Fstype: "ext4"},
		}, nil
	}
	_, err = collector.getPartitions(context.Background())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/", "/scratch/job-2")
}

func TestGetPartitionsUsageMetricsEmptySnapshotAndRemount(t *testing.T) {
	t.Parallel()
	mounts := []gopsutildisk.PartitionStat{{Mountpoint: "/scratch/job", Fstype: "ext4"}}
	collector, registry := newPartitionMetricsTestCollector(t, mounts)
	_, err := collector.getPartitions(context.Background())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/scratch/job")

	collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) { return nil, nil }
	_, err = collector.getPartitions(context.Background())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry)

	collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) { return mounts, nil }
	_, err = collector.getPartitions(context.Background())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/scratch/job")
}

func TestGetPartitionsUsageMetricsPreserveOtherFilteredMounts(t *testing.T) {
	t.Parallel()
	collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{
		{Mountpoint: "/", Fstype: "ext4"},
		{Mountpoint: "/scratch", Fstype: "xfs"},
		{Mountpoint: "/shared", Fstype: "nfs4"},
	})
	_, err := collector.getPartitions(context.Background(), WithFstype(DefaultExt4OrXfsFsTypeFunc))
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/", "/scratch")
	_, err = collector.getPartitions(context.Background(), WithFstype(DefaultNFSFsTypeFunc))
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/", "/scratch", "/shared")
	_, err = collector.getPartitions(context.Background(), WithMountPoint(func(path string) bool { return path == "/" }))
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/", "/scratch", "/shared")
}

func TestGetPartitionsUsageMetricsSkipUsage(t *testing.T) {
	t.Parallel()
	collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{{Mountpoint: "/", Fstype: "ext4"}})
	_, err := collector.getPartitions(context.Background(), WithSkipUsage())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry)
	_, err = collector.getPartitions(context.Background())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/")

	collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
		return []gopsutildisk.PartitionStat{
			{Mountpoint: "/", Fstype: "ext4"},
			{Mountpoint: "/new", Fstype: "ext4"},
		}, nil
	}
	collector.usage = func(context.Context, string) (*Usage, error) {
		t.Error("skip-usage collection invoked usage")
		return nil, errors.New("unexpected usage call")
	}
	_, err = collector.getPartitions(context.Background(), WithSkipUsage())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/")
	collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
		return []gopsutildisk.PartitionStat{{Mountpoint: "/new", Fstype: "ext4"}}, nil
	}
	_, err = collector.getPartitions(context.Background(), WithSkipUsage())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry)
}

func TestGetPartitionsUsageMetricsPreserveSnapshotOnEnumerationErrorAndRecover(t *testing.T) {
	t.Parallel()
	collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{{Mountpoint: "/", Fstype: "ext4"}})
	_, err := collector.getPartitions(context.Background())
	require.NoError(t, err)
	list := collector.list
	enumerationErr := errors.New("mount enumeration failed")
	collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) { return nil, enumerationErr }
	_, err = collector.getPartitions(context.Background())
	require.ErrorIs(t, err, enumerationErr)
	requireUsageMetricMounts(t, registry, "/")
	collector.list = list
	_, err = collector.getPartitions(context.Background())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/")
}

func TestGetPartitionsUsageMetricsStatAndUsageErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		statErr  error
		usageErr error
		wantErr  bool
	}{
		{name: "missing mount during stat", statErr: os.ErrNotExist},
		{name: "stat timeout", statErr: context.DeadlineExceeded},
		{name: "usage error", usageErr: errors.New("usage unavailable"), wantErr: true},
		{name: "missing mount during usage", usageErr: &os.PathError{Op: "statfs", Path: "/", Err: syscall.ENOENT}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{
				{Mountpoint: "/", Fstype: "ext4"},
				{Mountpoint: "/removed", Fstype: "ext4"},
			})
			_, err := collector.getPartitions(context.Background())
			require.NoError(t, err)
			collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
				return []gopsutildisk.PartitionStat{{Mountpoint: "/", Fstype: "ext4"}}, nil
			}
			collector.stat = func(context.Context, string) (os.FileInfo, error) { return nil, tt.statErr }
			collector.usage = func(context.Context, string) (*Usage, error) { return nil, tt.usageErr }
			_, err = collector.getPartitions(context.Background())
			if tt.wantErr {
				require.ErrorIs(t, err, tt.usageErr)
			} else {
				require.NoError(t, err)
			}
			// The full snapshot establishes that /removed vanished. A failed
			// stat also invalidates the prior timing for /; a completed usage
			// attempt still has a valid duration even if the attempt failed.
			if tt.statErr != nil {
				requireUsageMetricMounts(t, registry)
			} else {
				requireUsageMetricMounts(t, registry, "/")
			}
		})
	}
}

func TestGetPartitionsUsageMetricsRecordFailedUsageAttempt(t *testing.T) {
	t.Parallel()
	collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{{Mountpoint: "/failed", Fstype: "ext4"}})
	usageErr := errors.New("usage unavailable")
	collector.usage = func(context.Context, string) (*Usage, error) { return nil, usageErr }
	_, err := collector.getPartitions(context.Background())
	require.ErrorIs(t, err, usageErr)
	requireUsageMetricMounts(t, registry, "/failed")
}

func TestGetPartitionsUsageMetricsOldUsageCannotRestoreInvalidMount(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"removed", "stat failed", "remounted"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{{Mountpoint: "/old", Fstype: "ext4"}})
			usageStarted := make(chan struct{})
			releaseUsage := make(chan struct{})
			defer close(releaseUsage)
			collector.usage = func(context.Context, string) (*Usage, error) {
				close(usageStarted)
				<-releaseUsage
				return &Usage{TotalBytes: 100}, nil
			}
			finished := make(chan error, 1)
			go func() {
				_, err := collector.getPartitions(context.Background())
				finished <- err
			}()
			select {
			case <-usageStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("collection did not reach usage")
			}

			newCollector := collector
			if state == "stat failed" {
				newCollector.stat = func(context.Context, string) (os.FileInfo, error) { return nil, context.DeadlineExceeded }
			} else {
				newCollector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) { return nil, nil }
			}
			_, err := newCollector.getPartitions(context.Background())
			require.NoError(t, err)
			if state == "remounted" {
				newCollector.list = collector.list
				_, err = newCollector.getPartitions(context.Background(), WithSkipUsage())
				require.NoError(t, err)
			}
			requireUsageMetricMounts(t, registry)
			// Deferred close also releases the goroutine if an assertion fails.
			releaseUsage <- struct{}{}
			select {
			case err := <-finished:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("collection did not finish")
			}
			requireUsageMetricMounts(t, registry)
		})
	}
}

func TestGetPartitionsUsageMetricsOldEnumerationCannotRestoreSnapshot(t *testing.T) {
	t.Parallel()
	collector, registry := newPartitionMetricsTestCollector(t, nil)
	enumerationStarted := make(chan struct{})
	releaseEnumeration := make(chan struct{})
	defer close(releaseEnumeration)
	collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
		close(enumerationStarted)
		<-releaseEnumeration
		return []gopsutildisk.PartitionStat{{Mountpoint: "/old", Fstype: "ext4"}}, nil
	}
	finished := make(chan error, 1)
	go func() {
		_, err := collector.getPartitions(context.Background())
		finished <- err
	}()
	select {
	case <-enumerationStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("collection did not reach enumeration")
	}

	newCollector := collector
	newCollector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
		return []gopsutildisk.PartitionStat{{Mountpoint: "/new", Fstype: "ext4"}}, nil
	}
	_, err := newCollector.getPartitions(context.Background())
	require.NoError(t, err)
	requireUsageMetricMounts(t, registry, "/new")
	releaseEnumeration <- struct{}{}
	select {
	case err := <-finished:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("collection did not finish")
	}
	requireUsageMetricMounts(t, registry, "/new")
}

func TestGetPartitionsUsageMetricsOldCollectionCannotReplaceNewReading(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"stat", "usage"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{{Mountpoint: "/"}})
			newCollector := collector
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			if phase == "stat" {
				collector.stat = func(context.Context, string) (os.FileInfo, error) {
					close(entered)
					<-release
					return nil, context.DeadlineExceeded
				}
			} else {
				collector.usage = func(context.Context, string) (*Usage, error) {
					close(entered)
					<-release
					return &Usage{TotalBytes: 100}, nil
				}
			}
			finished := make(chan error, 1)
			go func() {
				_, err := collector.getPartitions(context.Background())
				finished <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("old collection did not reach the blocking operation")
			}
			_, err := newCollector.getPartitions(context.Background())
			require.NoError(t, err)
			requireUsageMetricMounts(t, registry, "/")
			current, err := registry.Gather()
			require.NoError(t, err)
			unblock()
			select {
			case err := <-finished:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("old collection did not finish")
			}
			afterOldCollection, err := registry.Gather()
			require.NoError(t, err)
			require.Equal(t, current, afterOldCollection, "an old result must not refresh or remove a newer mount timing")
		})
	}
}

func TestGetPartitionsUsageMetricsCanceledCollectionPreservesOtherReadings(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"before enumeration", "enumeration", "stat", "usage"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			mounts := []gopsutildisk.PartitionStat{{Mountpoint: "/"}, {Mountpoint: "/other-caller"}}
			collector, registry := newPartitionMetricsTestCollector(t, mounts)
			_, err := collector.getPartitions(context.Background())
			require.NoError(t, err)
			previous, err := registry.Gather()
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch phase {
			case "before enumeration":
				cancel()
				collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
					t.Fatal("a canceled request must not enumerate mounts")
					return nil, nil
				}
			case "enumeration":
				collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
					cancel()
					return nil, nil
				}
			case "stat":
				collector.stat = func(context.Context, string) (os.FileInfo, error) {
					cancel()
					return nil, context.Canceled
				}
			case "usage":
				collector.usage = func(context.Context, string) (*Usage, error) {
					cancel()
					return &Usage{TotalBytes: 100}, nil
				}
			}
			_, err = collector.getPartitions(ctx, WithMountPoint(func(path string) bool { return path == "/" }))
			require.ErrorIs(t, err, context.Canceled)
			current, err := registry.Gather()
			require.NoError(t, err)
			require.Equal(t, previous, current, "canceled work must not refresh a timing or remove another caller's sample")
		})
	}
}

func TestPartitionUsageMetricsCancellationWhileWaitingToPublish(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"snapshot", "observe", "discard"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			collector, registry := newPartitionMetricsTestCollector(t, []gopsutildisk.PartitionStat{{Mountpoint: "/"}})
			_, err := collector.getPartitions(context.Background())
			require.NoError(t, err)
			previous, err := registry.Gather()
			require.NoError(t, err)
			collectionID := collector.metrics.beginCollection()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered, finished := make(chan struct{}), make(chan struct{})
			collector.metrics.mu.Lock()
			go func() {
				close(entered)
				switch operation {
				case "snapshot":
					collector.metrics.updateMountPoints(ctx, collectionID, nil)
				case "observe":
					collector.metrics.observe(ctx, collectionID, "/", time.Hour)
				case "discard":
					collector.metrics.discard(ctx, collectionID, "/")
				}
				close(finished)
			}()
			<-entered
			cancel()
			collector.metrics.mu.Unlock()
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("canceled publication did not finish")
			}
			current, err := registry.Gather()
			require.NoError(t, err)
			require.Equal(t, previous, current)
		})
	}
}

func TestPartitionUsageMetricsResetRejectsInFlightCollectionAndAllowsReuse(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"enumeration", "usage"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			mounts := []gopsutildisk.PartitionStat{{Mountpoint: "/"}}
			collector, registry := newPartitionMetricsTestCollector(t, mounts)
			_, err := collector.getPartitions(context.Background())
			require.NoError(t, err)
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			if phase == "enumeration" {
				collector.list = func(context.Context, bool) ([]gopsutildisk.PartitionStat, error) {
					close(entered)
					<-release
					return mounts, nil
				}
			} else {
				collector.usage = func(context.Context, string) (*Usage, error) {
					close(entered)
					<-release
					return &Usage{TotalBytes: 100}, nil
				}
			}
			finished := make(chan error, 1)
			go func() {
				_, err := collector.getPartitions(context.Background())
				finished <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("collection did not reach the blocking operation")
			}
			collector.metrics.reset()
			collector.metrics.reset()
			requireUsageMetricMounts(t, registry)
			// A new runtime or another legitimate caller can publish immediately.
			newCollector, _ := newPartitionMetricsTestCollector(t, mounts)
			newCollector.metrics = collector.metrics
			_, err = newCollector.getPartitions(context.Background())
			require.NoError(t, err)
			requireUsageMetricMounts(t, registry, "/")
			current, err := registry.Gather()
			require.NoError(t, err)
			unblock()
			select {
			case err := <-finished:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("old collection did not finish")
			}
			afterOldCollection, err := registry.Gather()
			require.NoError(t, err)
			require.Equal(t, current, afterOldCollection, "an earlier runtime cannot overwrite a new runtime's sample")
		})
	}
}
