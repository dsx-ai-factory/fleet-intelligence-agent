// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package testutil provides deterministic fixtures for DCGM metric publishers.
package testutil

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	pkgmetrics "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
)

type metricInstance struct {
	nvidiadcgm.Instance
	devices []nvidiadcgm.DeviceInfo
}

type fieldReader struct {
	values       []nvidiadcgm.DeviceFieldValues
	err          error
	allowPartial bool
}

// MetricField describes an integer DCGM reading and its published contract.
type MetricField struct {
	ID      dcgm.Short
	Name    string
	Counter bool
}

// ComponentFactory wires a publisher to fake DCGM reads without native setup.
type ComponentFactory func(context.Context, context.CancelFunc, nvidiadcgm.Instance, *nvidiadcgm.HealthCache, nvidiadcgm.FieldValueReader) components.Component

func (i *metricInstance) DCGMExists() bool { return true }

func (i *metricInstance) GetDevices() []nvidiadcgm.DeviceInfo { return i.devices }

func (r *fieldReader) GetResult([]dcgm.Short) ([]nvidiadcgm.DeviceFieldValues, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.values, r.err
}

func (r *fieldReader) GetPartialResult(fields []dcgm.Short) ([]nvidiadcgm.DeviceFieldValues, error) {
	if r.allowPartial {
		return r.values, r.err
	}
	return r.GetResult(fields)
}

// CheckMetricLifecycle verifies replacement, recovery, invalid-read removal,
// counter values, and shutdown through a component's public Check lifecycle.
func CheckMetricLifecycle(t *testing.T, factory ComponentFactory, first MetricField, remaining ...MetricField) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	instance := &metricInstance{devices: []nvidiadcgm.DeviceInfo{{ID: 0, UUID: "GPU-current"}, {ID: 1, UUID: "GPU-gone"}}}
	reader := &fieldReader{}
	health := nvidiadcgm.NewHealthCache(ctx, instance, time.Minute)
	component := factory(ctx, cancel, instance, health, reader)
	t.Cleanup(func() { require.NoError(t, component.Close()) })
	read := func() map[string]*dto.MetricFamily {
		t.Helper()
		families, err := pkgmetrics.DefaultGatherer().Gather()
		require.NoError(t, err)
		result := make(map[string]*dto.MetricFamily)
		for _, family := range families {
			for _, metric := range family.Metric {
				for _, label := range metric.Label {
					if label.GetName() == pkgmetrics.MetricComponentLabelKey && label.GetValue() == component.Name() {
						result[family.GetName()] = family
					}
				}
			}
		}
		return result
	}
	deviceValues := func(fields ...dcgm.FieldValue_v1) []nvidiadcgm.DeviceFieldValues {
		return []nvidiadcgm.DeviceFieldValues{{DeviceID: 0, UUID: "GPU-current", Values: fields}}
	}
	assertSample := func(family *dto.MetricFamily, field MetricField, wantValue float64) {
		t.Helper()
		require.NotNil(t, family)
		require.Len(t, family.Metric, 1)
		metric := family.Metric[0]
		labels := make(map[string]string)
		for _, label := range metric.Label {
			labels[label.GetName()] = label.GetValue()
		}
		require.Equal(t, map[string]string{pkgmetrics.MetricComponentLabelKey: component.Name(), "gpu": "0", "uuid": "GPU-current"}, labels)
		if field.Counter {
			require.Equal(t, dto.MetricType_COUNTER, family.GetType())
			require.Equal(t, wantValue, metric.GetCounter().GetValue())
		} else {
			require.Equal(t, dto.MetricType_GAUGE, family.GetType())
			require.Equal(t, wantValue, metric.GetGauge().GetValue())
		}
	}
	currentFields := []dcgm.FieldValue_v1{integerField(first, 7)}
	goneFields := []dcgm.FieldValue_v1{integerField(first, 17)}
	for _, field := range remaining {
		currentFields = append(currentFields, integerField(field, 11))
		goneFields = append(goneFields, integerField(field, 19))
	}
	reader.values = deviceValues(currentFields...)
	reader.values = append(reader.values, nvidiadcgm.DeviceFieldValues{DeviceID: 1, UUID: "GPU-gone", Values: goneFields})
	component.Check()
	initial := read()
	require.Len(t, initial, 1+len(remaining))
	require.Contains(t, initial, first.Name)
	require.Len(t, initial[first.Name].Metric, 2)
	for _, field := range remaining {
		require.Contains(t, initial, field.Name)
		require.Len(t, initial[field.Name].Metric, 2)
	}

	instance.devices = instance.devices[:1]
	reader.values = deviceValues(integerField(first, 3))
	component.Check()
	current := read()
	require.Len(t, current, 1, "vanished GPU and missing latest field must both disappear")
	assertSample(current[first.Name], first, 3)

	reader.err = errors.New("latest DCGM read failed")
	component.Check()
	require.Empty(t, read(), "a failed read must retire previous samples")

	// A published partial batch retains the healthy GPU's readings while the
	// failed GPU and fields omitted from this check disappear. Health reporting
	// must still surface the error; InfoROM historically logs field errors only.
	reader.allowPartial = true
	reader.err = errors.New("device 1: partial DCGM read failed")
	reader.values = deviceValues(integerField(first, 9))
	failed := integerField(first, 99)
	failed.Status = dcgm.DCGM_ST_NO_DATA
	reader.values = append(reader.values, nvidiadcgm.DeviceFieldValues{DeviceID: 1, UUID: "GPU-gone", Values: []dcgm.FieldValue_v1{failed}})
	partial := component.Check()
	current = read()
	require.Len(t, current, 1)
	assertSample(current[first.Name], first, 9)
	if first.ID == dcgm.DCGM_FI_DEV_INFOROM_CONFIG_VALID {
		require.Empty(t, partial.HealthStates()[0].Error)
	} else {
		require.Contains(t, partial.HealthStates()[0].Error, reader.err.Error())
	}
	reader.values = nil
	component.Check()
	require.Empty(t, read(), "an all-failed partial batch must not inherit healthy samples")
	reader.allowPartial = false
	reader.err = nil
	reader.values = deviceValues(integerField(first, 5))
	component.Check()
	assertSample(read()[first.Name], first, 5)

	invalid := integerField(first, 99)
	invalid.Status = dcgm.DCGM_ST_NO_DATA
	reader.values = deviceValues(invalid)
	component.Check()
	require.Empty(t, read(), "failed status cannot expose a numeric payload")
	invalid = integerField(first, uint64(dcgm.DCGM_FT_INT64_BLANK))
	reader.values = deviceValues(invalid)
	component.Check()
	require.Empty(t, read(), "sentinels must remove previously published readings")
	invalid = integerField(first, 99)
	invalid.FieldType = dcgm.DCGM_FT_STRING
	reader.values = deviceValues(invalid)
	component.Check()
	require.Empty(t, read(), "non-numeric fields cannot be published as metrics")

	reader.values = deviceValues(integerField(first, 8))
	component.Check()
	assertSample(read()[first.Name], first, 8)
	require.NoError(t, component.Close())
	require.Empty(t, read(), "shutdown must remove the latest samples")
	component.Check()
	require.Empty(t, read(), "a stopped publisher must not restore samples")
}

func integerField(field MetricField, value uint64) dcgm.FieldValue_v1 {
	result := dcgm.FieldValue_v1{FieldID: field.ID, FieldType: dcgm.DCGM_FT_INT64}
	binary.LittleEndian.PutUint64(result.Value[:], value)
	return result
}
