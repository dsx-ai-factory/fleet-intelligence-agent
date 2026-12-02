// SPDX-FileCopyrightText: Copyright (c) 2024, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package dcgm

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type partialResultTestReader struct {
	values []DeviceFieldValues
	err    error
}

type explicitPartialResultTestReader struct {
	partialResultTestReader
	partialCalled bool
}

func (r *partialResultTestReader) GetResult([]dcgm.Short) ([]DeviceFieldValues, error) {
	return r.values, r.err
}

func (r *explicitPartialResultTestReader) GetPartialResult([]dcgm.Short) ([]DeviceFieldValues, error) {
	r.partialCalled = true
	return r.values, r.err
}

func newPartialResultTestCache(t *testing.T) (*FieldValueCache, *intervalCacheInstance) {
	t.Helper()
	instance := &intervalCacheInstance{
		mockDCGMInstance: mockDCGMInstance{
			dcgmExists: true,
			devices:    []DeviceInfo{{ID: 1, UUID: "GPU-1"}, {ID: 2, UUID: "GPU-2"}},
		},
		fields: []dcgm.Short{100, 1200},
	}
	instance.read = func(id uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		return partialResultTestValues(fields, int64(id), 10), nil
	}
	cache := NewFieldValueCache(context.Background(), instance, 30*time.Second)
	cache.fieldWatches = NewFieldWatches(instance.fields, 30*time.Second, CollectionIntervals{})
	fakeWatches(cache.fieldWatches)
	t.Cleanup(cache.Stop)
	return cache, instance
}

func partialResultTestValues(fields []dcgm.Short, value, timestamp int64) []dcgm.FieldValue_v1 {
	result := make([]dcgm.FieldValue_v1, 0, len(fields))
	for _, field := range fields {
		fieldTimestamp := timestamp
		if field == 1200 {
			// Extended native samples may legitimately repeat across cache polls.
			fieldTimestamp = 10
		}
		sample := dcgm.FieldValue_v1{FieldID: field, FieldType: dcgm.DCGM_FT_INT64, Status: dcgm.DCGM_ST_OK, TS: fieldTimestamp}
		binary.LittleEndian.PutUint64(sample.Value[:8], uint64(value))
		result = append(result, sample)
	}
	return result
}

func TestFieldValueCachePartialResultPreservesSuccessfulDevicesAndErrors(t *testing.T) {
	t.Parallel()
	cache, instance := newPartialResultTestCache(t)
	require.NoError(t, cache.Poll())
	readErr := errors.New("device read failed")
	instance.read = func(id uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		if id == 2 {
			return nil, readErr
		}
		return partialResultTestValues(fields, 11, 20), nil
	}
	require.ErrorIs(t, cache.Poll(), readErr)
	values, err := cache.GetPartialResult(instance.fields)
	require.ErrorIs(t, err, readErr)
	require.Len(t, values, 1)
	require.Equal(t, uint(1), values[0].DeviceID)
	require.Equal(t, "GPU-1", values[0].UUID)
	require.Equal(t, int64(11), values[0].Values[0].Int64())
	require.Equal(t, int64(20), values[0].Values[0].TS)
	require.Equal(t, int64(10), values[0].Values[1].TS)
	// Health/error consumers retain their existing all-or-nothing contract.
	strict, strictErr := cache.GetResult(instance.fields)
	require.Nil(t, strict)
	require.Same(t, err, strictErr)
	preserved, preservedErr := cache.GetResultPreservingFieldErrors(instance.fields)
	require.Nil(t, preserved)
	require.Same(t, err, preservedErr)
	metricValues, metricErr := GetMetricFieldValues(cache, instance.fields)
	require.Equal(t, values, metricValues)
	require.Same(t, err, metricErr)

	instance.read = func(uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) { return nil, readErr }
	require.ErrorIs(t, cache.Poll(), readErr)
	values, err = cache.GetPartialResult(instance.fields)
	require.ErrorIs(t, err, readErr)
	require.Empty(t, values, "all failed devices must omit the previous partial batch")

	instance.read = func(id uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		return partialResultTestValues(fields, int64(id)+20, 30), nil
	}
	require.NoError(t, cache.Poll())
	values, err = cache.GetPartialResult(instance.fields)
	require.NoError(t, err)
	require.Len(t, values, 2)
	for _, device := range values {
		require.Equal(t, int64(device.DeviceID)+20, device.Values[0].Int64())
		require.Equal(t, int64(30), device.Values[0].TS)
		require.Equal(t, int64(10), device.Values[1].TS)
	}
	strict, err = cache.GetResult(instance.fields)
	require.NoError(t, err)
	require.Equal(t, values, strict)
}

func TestFieldValueCachePartialResultInvalidatedByResetAndStop(t *testing.T) {
	t.Parallel()
	cache, instance := newPartialResultTestCache(t)
	require.NoError(t, cache.Poll())
	cache.resetAfterReconnect()
	values, err := cache.GetPartialResult(instance.fields)
	require.NoError(t, err)
	require.Empty(t, values)
	require.NoError(t, cache.Poll())
	values, err = cache.GetPartialResult(instance.fields)
	require.NoError(t, err)
	require.Len(t, values, 2)
	cache.Stop()
	values, err = cache.GetPartialResult(instance.fields)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, values)
}

func TestFieldValueCachePartialResultInvalidatedBySetupFailure(t *testing.T) {
	t.Parallel()
	cache, instance := newPartialResultTestCache(t)
	require.NoError(t, cache.Poll())
	cache.fieldWatches.Reset()
	create := cache.fieldWatches.create
	setupErr := errors.New("field setup failed")
	cache.fieldWatches.create = func(string, []dcgm.Short) (dcgm.FieldHandle, error) { return dcgm.FieldHandle{}, setupErr }
	require.ErrorIs(t, cache.SetupFieldWatching(), setupErr)
	values, err := cache.GetPartialResult(instance.fields)
	require.ErrorIs(t, err, setupErr)
	require.Empty(t, values, "setup failure cannot expose a prior successful poll")
	strict, strictErr := cache.GetResult(instance.fields)
	require.Nil(t, strict)
	require.Same(t, err, strictErr)
	cache.fieldWatches.create = create
	require.NoError(t, cache.Poll())
	values, err = cache.GetPartialResult(instance.fields)
	require.NoError(t, err)
	require.Len(t, values, 2)
}

func TestFieldValueCachePartialResultInvalidatedWhileDCGMUnavailable(t *testing.T) {
	t.Parallel()
	for _, unavailablePoll := range []bool{false, true} {
		t.Run(map[bool]string{false: "reader detects unavailability", true: "poll detects unavailability"}[unavailablePoll], func(t *testing.T) {
			t.Parallel()
			cache, instance := newPartialResultTestCache(t)
			require.NoError(t, cache.Poll())
			instance.dcgmExists = false
			if unavailablePoll {
				require.NoError(t, cache.Poll())
			} else {
				values, err := cache.GetPartialResult(instance.fields)
				require.ErrorContains(t, err, "not available")
				require.Empty(t, values)
			}
			instance.dcgmExists = true
			values, err := cache.GetPartialResult(instance.fields)
			require.NoError(t, err)
			require.Empty(t, values, "availability alone must not revive the prior batch")
			require.NoError(t, cache.Poll())
			values, err = cache.GetPartialResult(instance.fields)
			require.NoError(t, err)
			require.Len(t, values, 2)
		})
	}
}

func TestGetMetricFieldValuesRequiresExplicitPartialReader(t *testing.T) {
	t.Parallel()
	readErr := errors.New("collection failed")
	values := []DeviceFieldValues{{DeviceID: 1, UUID: "GPU-1"}}
	reader := partialResultTestReader{values: values, err: readErr}
	got, err := GetMetricFieldValues(&reader, nil)
	require.Same(t, readErr, err)
	require.Nil(t, got, "legacy readers must not accidentally expose values accompanying an error")
	reader.err = nil
	got, err = GetMetricFieldValues(&reader, nil)
	require.NoError(t, err)
	require.Equal(t, values, got)
	reader.err = readErr
	partial := &explicitPartialResultTestReader{partialResultTestReader: reader}
	got, err = GetMetricFieldValues(partial, nil)
	require.True(t, partial.partialCalled)
	require.Equal(t, values, got)
	require.Same(t, readErr, err)
}

// TestFieldValueCache_SetupFailureStoresError documents that setup errors
// are stored in lastError and can be retrieved via GetResult().
func TestFieldValueCache_SetupFailureStoresError(t *testing.T) {
	ctx := context.Background()

	// Create cache with nil instance (simulates DCGM unavailable)
	fc := NewFieldValueCache(ctx, nil, time.Second)

	// Attempt setup with no instance should return early (no error)
	err := fc.SetupFieldWatchingWithName("test-group")
	assert.NoError(t, err, "setup with nil instance should return nil")

	// GetResult should return an error because instance is nil
	result, err := fc.GetResult(nil)
	assert.Error(t, err, "GetResult with nil instance should return error")
	assert.Contains(t, err.Error(), "DCGM instance not available", "error should indicate DCGM unavailable")
	assert.Empty(t, result, "GetResult with nil instance should return empty result")
}

// TestFieldValueCache_GetResultReturnsLastError verifies that when lastError
// is set (e.g., from a setup failure), GetResult() returns that error.
func TestFieldValueCache_GetResultReturnsLastError(t *testing.T) {
	ctx := context.Background()
	fc := NewFieldValueCache(ctx, nil, time.Second)

	// Manually set lastError to simulate a setup failure
	fc.mu.Lock()
	fc.lastError = assert.AnError
	fc.mu.Unlock()

	// GetResult should return the stored error
	result, err := fc.GetResult(nil)
	assert.Error(t, err, "GetResult should return lastError")
	assert.Equal(t, assert.AnError, err, "GetResult should return the exact error stored")
	assert.Empty(t, result, "GetResult should return empty result when error is set")
}

// TestFieldValueCache_NoInstanceReturnsError documents behavior when
// instance is nil - it should return an error to components.
func TestFieldValueCache_NoInstanceReturnsError(t *testing.T) {
	ctx := context.Background()
	fc := NewFieldValueCache(ctx, nil, time.Second)

	result, err := fc.GetResult(nil)
	assert.Error(t, err, "GetResult with nil instance should return error")
	assert.Contains(t, err.Error(), "DCGM instance not available", "error should indicate DCGM unavailable")
	assert.Empty(t, result, "GetResult with nil instance should return empty result")
}

// TestFieldValueCache_SetupWithNoFields documents that setup with no
// registered fields returns early without error.
func TestFieldValueCache_SetupWithNoFields(t *testing.T) {
	ctx := context.Background()

	// Create a mock instance that returns DCGMExists() = true but no watched fields
	mockInstance := &mockDCGMInstance{dcgmExists: true}
	fc := NewFieldValueCache(ctx, mockInstance, time.Second)

	// Setup should return early because no fields are registered
	err := fc.SetupFieldWatchingWithName("test-group")
	assert.NoError(t, err, "setup with no fields should return nil")
}

func TestFieldValueCache_ResetAfterReconnectCallback(t *testing.T) {
	ctx := context.Background()
	mockInstance := &mockReconnectRegistrarInstance{
		mockDCGMInstance: mockDCGMInstance{dcgmExists: true},
	}

	fc := NewFieldValueCache(ctx, mockInstance, time.Second)
	assert.NotNil(t, mockInstance.callback, "reconnect callback should be registered")

	fc.mu.Lock()
	fc.lastError = assert.AnError
	fc.lastUpdate = time.Now()
	fc.values[1] = map[dcgm.Short]dcgm.FieldValue_v1{}
	fc.mu.Unlock()

	mockInstance.callback()

	fc.mu.RLock()
	defer fc.mu.RUnlock()
	assert.Nil(t, fc.lastError, "callback should clear cached errors")
	assert.True(t, fc.lastUpdate.IsZero(), "callback should reset last update timestamp")
	assert.Empty(t, fc.values, "callback should clear cached values")
}

func TestGetResultPreservingFieldErrorsRetainsSentinelPayload(t *testing.T) {
	const deviceID = uint(7)
	fieldValue := dcgm.FieldValue_v1{
		FieldID:   dcgm.DCGM_FI_DEV_PERSISTENCE_MODE,
		FieldType: dcgm.DCGM_FT_INT64,
		Status:    dcgm.DCGM_ST_GPU_IS_LOST,
	}
	// Failed DCGM fields commonly carry a sentinel payload. The regular result
	// path must keep filtering it, while the opt-in compatibility path retains
	// the status without requiring callers to decode this payload.
	sentinel := int64(dcgm.DCGM_FT_INT64_BLANK)
	binary.LittleEndian.PutUint64(fieldValue.Value[:8], uint64(sentinel))

	mockInstance := &mockDCGMInstance{
		dcgmExists: true,
		devices:    []DeviceInfo{{ID: deviceID, UUID: "GPU-7"}},
	}
	fc := NewFieldValueCache(context.Background(), mockInstance, time.Second)
	fc.values[deviceID] = map[dcgm.Short]dcgm.FieldValue_v1{
		dcgm.DCGM_FI_DEV_PERSISTENCE_MODE: fieldValue,
	}

	regular, err := fc.GetResult([]dcgm.Short{dcgm.DCGM_FI_DEV_PERSISTENCE_MODE})
	assert.NoError(t, err)
	assert.Empty(t, regular)

	preserved, err := fc.GetResultPreservingFieldErrors([]dcgm.Short{dcgm.DCGM_FI_DEV_PERSISTENCE_MODE})
	assert.NoError(t, err)
	if assert.Len(t, preserved, 1) && assert.Len(t, preserved[0].Values, 1) {
		assert.Equal(t, dcgm.DCGM_ST_GPU_IS_LOST, preserved[0].Values[0].Status)
	}
}

// mockDCGMInstance is a minimal mock for testing field cache behavior
type mockDCGMInstance struct {
	dcgmExists bool
	devices    []DeviceInfo
}

func (m *mockDCGMInstance) DCGMExists() bool {
	return m.dcgmExists
}

func (m *mockDCGMInstance) AddEntityToGroup(entityID uint) error {
	return nil
}

func (m *mockDCGMInstance) AddHealthWatch(system dcgm.HealthSystem) error {
	return nil
}

func (m *mockDCGMInstance) RemoveHealthWatch(system dcgm.HealthSystem) error {
	return nil
}

func (m *mockDCGMInstance) HealthCheck(system dcgm.HealthSystem) (dcgm.HealthResult, []dcgm.Incident, error) {
	var result dcgm.HealthResult
	return result, nil, nil
}

func (m *mockDCGMInstance) AddFieldsToWatch(fields []dcgm.Short) error {
	return nil
}

func (m *mockDCGMInstance) GetWatchedFields() []dcgm.Short {
	return nil // No fields registered
}

func (m *mockDCGMInstance) RemoveFieldsFromWatch(fields []dcgm.Short) error {
	return nil
}

func (m *mockDCGMInstance) GetLatestValuesForFields(deviceID uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
	return nil, nil
}

func (m *mockDCGMInstance) GetGroupHandle() dcgm.GroupHandle {
	return dcgm.GroupHandle{}
}

func (m *mockDCGMInstance) GetDevices() []DeviceInfo {
	return m.devices
}

func (m *mockDCGMInstance) Shutdown() error {
	return nil
}

type mockReconnectRegistrarInstance struct {
	mockDCGMInstance
	callback func()
}

func (m *mockReconnectRegistrarInstance) RegisterReconnectCallback(callback func()) {
	m.callback = callback
}
