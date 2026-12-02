// Copyright 2024 Lepton AI Inc
// Source: https://github.com/leptonai/gpud

package disk

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/shirou/gopsutil/v4/disk"

	pkgmetrics "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics"
)

var (
	componentLabel = prometheus.Labels{
		pkgmetrics.MetricComponentLabelKey: "disk",
	}

	metricGetUsageSeconds = newPartitionUsageMetrics()
)

type partitionUsageMetrics struct {
	mu               sync.Mutex
	nextCollectionID uint64
	collectionID     uint64
	mountPoints      map[string]uint64
	gauge            *prometheus.GaugeVec
}

func newPartitionUsageMetrics() *partitionUsageMetrics {
	gauge := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "",
			Subsystem: "disk",
			Name:      "get_usage_seconds",
			Help:      "tracks the time taken to get disk usage",
		},
		[]string{pkgmetrics.MetricComponentLabelKey, "mount_point"}, // label is the mount point
	).MustCurryWith(componentLabel)
	return &partitionUsageMetrics{gauge: gauge}
}

// ResetUsageMetrics retires disk-usage timing samples when their runtime stops.
// Collections already in flight cannot restore them. A later GetPartitions
// call can collect metrics again, including callers outside the disk component.
func ResetUsageMetrics() {
	metricGetUsageSeconds.reset()
}

func (m *partitionUsageMetrics) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextCollectionID++
	m.collectionID = m.nextCollectionID
	m.mountPoints = nil
	m.gauge.Reset()
}

func (m *partitionUsageMetrics) beginCollection() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextCollectionID++
	return m.nextCollectionID
}

func (m *partitionUsageMetrics) updateMountPoints(ctx context.Context, collectionID uint64, partitions []disk.PartitionStat) {
	mountPoints := make(map[string]uint64, len(partitions))
	for _, p := range partitions {
		mountPoints[p.Mountpoint] = collectionID
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	// A slower enumeration must not replace a newer mount snapshot.
	if collectionID <= m.collectionID {
		return
	}
	for mountPoint := range m.mountPoints {
		if _, ok := mountPoints[mountPoint]; !ok {
			m.gauge.DeleteLabelValues(mountPoint)
		} else {
			// Preserve the most recent observation across differently filtered scans.
			mountPoints[mountPoint] = m.mountPoints[mountPoint]
		}
	}
	m.mountPoints = mountPoints
	m.collectionID = collectionID
}

func (m *partitionUsageMetrics) observe(ctx context.Context, collectionID uint64, mountPoint string, took time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	// A usage call can finish after another scan discovers that its mount is gone.
	if generation, ok := m.mountPoints[mountPoint]; !ok || collectionID < generation {
		return
	}
	m.mountPoints[mountPoint] = collectionID
	m.gauge.WithLabelValues(mountPoint).Set(took.Seconds())
}

func (m *partitionUsageMetrics) discard(ctx context.Context, collectionID uint64, mountPoint string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if generation, ok := m.mountPoints[mountPoint]; !ok || collectionID < generation {
		return
	}
	// Remember this failed observation so an older usage call cannot restore it.
	m.mountPoints[mountPoint] = collectionID
	m.gauge.DeleteLabelValues(mountPoint)
}

func init() {
	pkgmetrics.MustRegister(
		metricGetUsageSeconds.gauge,
	)
}
