// SPDX-FileCopyrightText: Copyright (c) 2024, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dcgm

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"
)

func TestHealthCheckDirectGroupHandleNotReadyIsTransient(t *testing.T) {
	inst := &healthCacheMockInstance{
		dcgmExists:   true,
		groupHandle:  dcgm.GroupHandle{},
		watchedField: []dcgm.Short{},
	}

	_, err := healthCheckDirect(inst)
	if err == nil {
		t.Fatalf("expected error for uninitialized group handle")
	}
	if !errors.Is(err, errTransientGroupNotReady) {
		t.Fatalf("expected transient group-not-ready error, got: %v", err)
	}
}

func TestHealthCachePollSkipsUninitializedGroupHandle(t *testing.T) {
	hc := NewHealthCache(
		context.Background(),
		&healthCacheMockInstance{
			dcgmExists:   true,
			groupHandle:  dcgm.GroupHandle{},
			watchedField: []dcgm.Short{},
		},
		time.Second,
	)

	if err := hc.Poll(); err != nil {
		t.Fatalf("Poll() should treat uninitialized group handle as transient, got: %v", err)
	}

	_, _, err := hc.GetResult(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Fatalf("GetResult() should not store transient group errors, got: %v", err)
	}
}

// TestHealthCacheSkipsUnavailableSession preserves polling behavior while offline.
func TestHealthCacheSkipsUnavailableSession(t *testing.T) {
	hc := NewHealthCache(context.Background(), NewNoOp(), time.Second)
	t.Cleanup(hc.Stop)
	hc.check = func(Instance) (*dcgm.HealthResponse, error) {
		t.Fatal("an unavailable session must not admit a native health check")
		return nil, nil
	}
	require.NoError(t, hc.Poll())
	_, _, err := hc.GetResult(dcgm.DCGM_HEALTH_WATCH_PCIE)
	require.ErrorIs(t, err, ErrDCGMUnavailable)
}

// TestHealthCachePreservesConnectionAndTimeoutErrors checks error propagation and recovery.
func TestHealthCachePreservesConnectionAndTimeoutErrors(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
	}{
		{"connection", &dcgm.Error{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID}},
		{"timeout", &dcgm.Error{Code: dcgm.DCGM_ST_TIMEOUT}},
	} {
		t.Run(test.name, func(t *testing.T) {
			inst := &mockDCGMInstance{dcgmExists: true}
			hc := NewHealthCache(context.Background(), inst, time.Second)
			t.Cleanup(hc.Stop)
			hc.check = func(Instance) (*dcgm.HealthResponse, error) { return nil, test.err }
			require.ErrorIs(t, hc.Poll(), test.err)
			_, _, err := hc.GetResult(dcgm.DCGM_HEALTH_WATCH_PCIE)
			require.ErrorIs(t, err, test.err)
			hc.resetAfterReconnect()
			_, _, err = hc.GetResult(dcgm.DCGM_HEALTH_WATCH_PCIE)
			require.NoError(t, err, "reset clears errors from the retired session")
			hc.check = func(Instance) (*dcgm.HealthResponse, error) { return &dcgm.HealthResponse{}, nil }
			require.NoError(t, hc.Poll())
			health, incidents, err := hc.GetResult(dcgm.DCGM_HEALTH_WATCH_PCIE)
			require.NoError(t, err)
			require.Equal(t, dcgm.DCGM_HEALTH_RESULT_PASS, health)
			require.Empty(t, incidents)
		})
	}
}

// TestHealthCacheRejectsRetiredResult prevents a late PASS or error from replacing reset state.
func TestHealthCacheRejectsRetiredResult(t *testing.T) {
	for _, lateError := range []error{nil, &dcgm.Error{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID}} {
		synctest.Test(t, func(t *testing.T) {
			inst := &mockDCGMInstance{dcgmExists: true}
			hc := NewHealthCache(context.Background(), inst, time.Second)
			t.Cleanup(hc.Stop)
			entered, unblock := make(chan struct{}), make(chan struct{})
			hc.check = func(Instance) (*dcgm.HealthResponse, error) {
				close(entered)
				<-unblock
				return &dcgm.HealthResponse{}, lateError
			}
			polled := make(chan error, 1)
			go func() { polled <- hc.Poll() }()
			<-entered
			hc.resetAfterReconnect()
			close(unblock)
			require.NoError(t, <-polled)
			health, incidents, err := hc.GetResult(dcgm.DCGM_HEALTH_WATCH_PCIE)
			require.NoError(t, err)
			require.Equal(t, dcgm.DCGM_HEALTH_RESULT_PASS, health)
			require.Empty(t, incidents)
			require.Zero(t, hc.GetLastUpdateTime())
		})
	}
}

// TestHealthCacheRegistersResetCallback checks invalidation of retired collection.
func TestHealthCacheRegistersResetCallback(t *testing.T) {
	inst := &mockReconnectRegistrarInstance{mockDCGMInstance: mockDCGMInstance{dcgmExists: true}}
	hc := NewHealthCache(context.Background(), inst, time.Second)
	t.Cleanup(hc.Stop)
	require.NotNil(t, inst.callback)
	hc.check = func(Instance) (*dcgm.HealthResponse, error) { return &dcgm.HealthResponse{}, nil }
	require.NoError(t, hc.Poll())
	inst.callback()
	health, incidents, err := hc.GetResult(dcgm.DCGM_HEALTH_WATCH_THERMAL)
	require.NoError(t, err)
	require.Equal(t, dcgm.DCGM_HEALTH_RESULT_PASS, health)
	require.Empty(t, incidents)
	require.Zero(t, hc.GetLastUpdateTime())
}

// Logical invalidation must reject a delayed result even before reset callbacks run.
func TestHealthCacheRejectsRetiredNativeGeneration(t *testing.T) {
	for _, lateError := range []error{nil, &dcgm.Error{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID}} {
		inst := &cacheGenerationInstance{Instance: &mockDCGMInstance{dcgmExists: true}}
		hc := NewHealthCache(context.Background(), inst, time.Second)
		t.Cleanup(hc.Stop)
		hc.check = func(Instance) (*dcgm.HealthResponse, error) {
			inst.generation.Add(1)
			hc.mu.Lock()
			hc.results[dcgm.DCGM_HEALTH_WATCH_PCIE] = SystemHealthResult{Health: dcgm.DCGM_HEALTH_RESULT_WARN}
			hc.mu.Unlock()
			return &dcgm.HealthResponse{}, lateError
		}
		require.NoError(t, hc.Poll())
		health, _, err := hc.GetResult(dcgm.DCGM_HEALTH_WATCH_PCIE)
		require.NoError(t, err)
		require.Equal(t, dcgm.DCGM_HEALTH_RESULT_WARN, health)
		require.Zero(t, inst.reported.Load(), "a retired error must not invalidate the replacement session")
	}
}

type healthCacheMockInstance struct {
	dcgmExists   bool
	groupHandle  dcgm.GroupHandle
	watchedField []dcgm.Short
}

func (m *healthCacheMockInstance) DCGMExists() bool { return m.dcgmExists }

func (m *healthCacheMockInstance) AddEntityToGroup(entityID uint) error { return nil }

func (m *healthCacheMockInstance) AddHealthWatch(system dcgm.HealthSystem) error { return nil }

func (m *healthCacheMockInstance) RemoveHealthWatch(system dcgm.HealthSystem) error { return nil }

func (m *healthCacheMockInstance) HealthCheck(system dcgm.HealthSystem) (dcgm.HealthResult, []dcgm.Incident, error) {
	return dcgm.DCGM_HEALTH_RESULT_PASS, nil, nil
}

func (m *healthCacheMockInstance) AddFieldsToWatch(fields []dcgm.Short) error {
	m.watchedField = append(m.watchedField, fields...)
	return nil
}

func (m *healthCacheMockInstance) GetWatchedFields() []dcgm.Short {
	fieldsCopy := make([]dcgm.Short, len(m.watchedField))
	copy(fieldsCopy, m.watchedField)
	return fieldsCopy
}

func (m *healthCacheMockInstance) RemoveFieldsFromWatch(fields []dcgm.Short) error { return nil }

func (m *healthCacheMockInstance) GetLatestValuesForFields(deviceID uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
	return nil, nil
}

func (m *healthCacheMockInstance) GetGroupHandle() dcgm.GroupHandle { return m.groupHandle }

func (m *healthCacheMockInstance) GetDevices() []DeviceInfo { return nil }

func (m *healthCacheMockInstance) Shutdown() error { return nil }
