// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ethernet

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestMetricSnapshotRemovesVanishedInterfacesAndUnreadableCounters(t *testing.T) {
	originalPath := sysClassNetPath
	sysClassNetPath = filepath.Join(t.TempDir(), "net")
	t.Cleanup(func() { sysClassNetPath = originalPath })
	base := filepath.Join(sysClassNetPath, "eth0")
	touch(t, filepath.Join(base, "device"))
	writeFile(t, filepath.Join(base, "type"), "1\n")
	writeFile(t, filepath.Join(base, "operstate"), "up\n")
	writeFile(t, filepath.Join(base, "carrier"), "1\n")
	for _, name := range []string{"rx_bytes", "rx_packets", "rx_errors", "rx_dropped", "tx_bytes", "tx_packets", "tx_errors", "tx_dropped"} {
		writeFile(t, filepath.Join(base, "statistics", name), "123\n")
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &component{ctx: ctx, cancel: cancel}
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	c.Check()
	require.Equal(t, 9, countSnapshotMetrics(t))
	require.NoError(t, os.Remove(filepath.Join(base, "statistics", "rx_bytes")))
	c.Check()
	require.Equal(t, 8, countSnapshotMetrics(t))
	require.Zero(t, countSnapshotMetrics(t, "network_ethernet_rx_bytes"))
	writeFile(t, filepath.Join(base, "statistics", "rx_bytes"), "456\n")
	c.Check()
	require.Equal(t, 9, countSnapshotMetrics(t))
	require.NoError(t, os.RemoveAll(base))
	c.Check()
	require.Zero(t, countSnapshotMetrics(t))
	require.NoError(t, os.RemoveAll(sysClassNetPath))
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
