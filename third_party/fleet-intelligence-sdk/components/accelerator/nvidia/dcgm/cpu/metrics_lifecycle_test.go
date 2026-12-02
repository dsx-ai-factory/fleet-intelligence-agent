// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cpu

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"

	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestCheckMetricLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &component{ctx: ctx, cancel: cancel, dcgmInstance: &mockDCGMInstance{dcgmExists: true}, fieldSetupComplete: true, cpuEntities: []uint{0, 1}}
	c.fieldWatches = nvidiadcgm.NewFieldWatches(cpuLevelFields, time.Minute, nvidiadcgm.CollectionIntervals{})
	c.cpuGroupHandle.SetHandle(1)
	t.Cleanup(func() {
		c.cpuGroupHandle = dcgm.GroupHandle{}
		require.NoError(t, c.Close())
	})
	registry := prometheus.NewRegistry()
	registry.MustRegister(metricSnapshot)
	field := func(id dcgm.Short, value float64) dcgm.FieldValue_v1 {
		result := dcgm.FieldValue_v1{FieldID: id, FieldType: dcgm.DCGM_FT_DOUBLE}
		binary.LittleEndian.PutUint64(result.Value[:], math.Float64bits(value))
		return result
	}
	values := map[uint][]dcgm.FieldValue_v1{
		0: {field(dcgm.DCGM_FI_DEV_CPU_TEMP_CURRENT, 50), field(dcgm.DCGM_FI_DEV_CPU_POWER_UTIL_CURRENT, 100)},
		1: {field(dcgm.DCGM_FI_DEV_CPU_TEMP_CURRENT, 51)},
	}
	var readErr error
	c.readFields = func(_ dcgm.Field_Entity_Group, entity uint, _ []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		return values[entity], readErr
	}
	c.Check()
	families, err := registry.Gather()
	require.NoError(t, err)
	require.Len(t, families, 2)

	c.cpuEntities = []uint{0}
	values[0] = []dcgm.FieldValue_v1{field(dcgm.DCGM_FI_DEV_CPU_TEMP_CURRENT, 55)}
	c.Check()
	families, err = registry.Gather()
	require.NoError(t, err)
	require.Len(t, families, 1)
	require.Equal(t, "dcgm_fi_dev_cpu_temp_current", families[0].GetName())
	require.Len(t, families[0].Metric, 1)
	require.Equal(t, float64(55), families[0].Metric[0].GetGauge().GetValue())

	readErr = errors.New("CPU read failed")
	c.Check()
	families, err = registry.Gather()
	require.NoError(t, err)
	require.Empty(t, families)
	readErr = nil
	for _, invalid := range []dcgm.FieldValue_v1{
		{FieldID: dcgm.DCGM_FI_DEV_CPU_TEMP_CURRENT, FieldType: dcgm.DCGM_FT_DOUBLE, Status: dcgm.DCGM_ST_NO_DATA},
		field(dcgm.DCGM_FI_DEV_CPU_TEMP_CURRENT, math.NaN()),
		field(dcgm.DCGM_FI_DEV_CPU_TEMP_CURRENT, math.Inf(1)),
	} {
		values[0] = []dcgm.FieldValue_v1{invalid}
		c.Check()
		families, err = registry.Gather()
		require.NoError(t, err)
		require.Empty(t, families)
	}
	values[0] = []dcgm.FieldValue_v1{field(dcgm.DCGM_FI_DEV_CPU_TEMP_CURRENT, 60)}
	c.Check()
	families, err = registry.Gather()
	require.NoError(t, err)
	require.Len(t, families, 1)
	c.resetAfterReconnect()
	families, err = registry.Gather()
	require.NoError(t, err)
	require.Empty(t, families, "reconnecting must retire old-session CPU samples")
	c.fieldSetupComplete = true
	c.cpuEntities = []uint{0}
	c.cpuGroupHandle.SetHandle(1)
	c.Check()
	c.cpuGroupHandle = dcgm.GroupHandle{}
	require.NoError(t, c.Close())
	families, err = registry.Gather()
	require.NoError(t, err)
	require.Empty(t, families)
}
