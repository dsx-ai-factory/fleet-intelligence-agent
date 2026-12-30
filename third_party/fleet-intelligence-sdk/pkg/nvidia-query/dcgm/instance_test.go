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
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"

	dcgmendpoint "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm/endpoint"
)

func TestNewConnectedInstanceTriesCandidatesInOrder(t *testing.T) {
	originalDCGMInitFunc := dcgmInitFunc
	originalDCGMNewDefaultGroupFunc := dcgmNewDefaultGroupFunc
	originalGetSupportedDevices := getSupportedDevicesForInventory
	t.Cleanup(func() {
		dcgmInitFunc = originalDCGMInitFunc
		dcgmNewDefaultGroupFunc = originalDCGMNewDefaultGroupFunc
		getSupportedDevicesForInventory = originalGetSupportedDevices
	})

	t.Setenv("DCGM_URL", "")
	t.Setenv("DCGM_URLS", "legacy-dcgm:5555,dra-dcgm:5555")
	var attempted []string
	dcgmInitFunc = func(candidate dcgmendpoint.Candidate) (func(), error) {
		attempted = append(attempted, candidate.Address)
		if candidate.Address == "legacy-dcgm:5555" {
			return nil, errors.New("unavailable")
		}
		return func() {}, nil
	}
	getSupportedDevicesForInventory = func() ([]uint, error) { return nil, nil }
	dcgmNewDefaultGroupFunc = func(string) (dcgm.GroupHandle, error) { return dcgm.GroupHandle{}, nil }

	inst, err := newConnectedInstance("fallback-test")
	if err != nil {
		t.Fatalf("newConnectedInstance() error = %v", err)
	}
	if inst == nil || !inst.DCGMExists() {
		t.Fatal("expected a connected DCGM instance")
	}
	if !slices.Equal(attempted, []string{"legacy-dcgm:5555", "dra-dcgm:5555"}) {
		t.Fatalf("unexpected attempt order: %v", attempted)
	}
	wantCandidates := []dcgmendpoint.Candidate{{Address: "legacy-dcgm:5555"}, {Address: "dra-dcgm:5555"}}
	if got := dcgmendpoint.ResolveFromEnv(); !slices.Equal(got, wantCandidates) {
		t.Fatalf("endpoint candidates changed after selection: got %v, want %v", got, wantCandidates)
	}
}

func TestNewConnectedInstanceCleansUpWhenGroupCreationFails(t *testing.T) {
	originalDCGMInitFunc := dcgmInitFunc
	originalDCGMNewDefaultGroupFunc := dcgmNewDefaultGroupFunc
	originalGetSupportedDevices := getSupportedDevicesForInventory
	defer func() {
		dcgmInitFunc = originalDCGMInitFunc
		dcgmNewDefaultGroupFunc = originalDCGMNewDefaultGroupFunc
		getSupportedDevicesForInventory = originalGetSupportedDevices
	}()

	cleanupCalled := false
	dcgmInitFunc = func(_ dcgmendpoint.Candidate) (func(), error) {
		return func() {
			cleanupCalled = true
		}, nil
	}
	getSupportedDevicesForInventory = func() ([]uint, error) {
		return nil, nil
	}

	expectedErr := errors.New("invalid group name")
	dcgmNewDefaultGroupFunc = func(_ string) (dcgm.GroupHandle, error) {
		return dcgm.GroupHandle{}, expectedErr
	}

	inst, err := newConnectedInstance("invalid group")
	if err == nil {
		t.Fatalf("expected newConnectedInstance() to fail")
	}
	if inst != nil {
		t.Fatalf("expected nil instance on group creation failure")
	}
	if !errors.Is(err, expectedErr) {
		t.Fatalf("expected error %v, got %v", expectedErr, err)
	}
	if !cleanupCalled {
		t.Fatalf("expected DCGM cleanup to be called when group creation fails")
	}
}

func TestNewConnectedInstanceFailsWhenDeviceEnumerationFails(t *testing.T) {
	originalDCGMInitFunc := dcgmInitFunc
	originalDCGMNewDefaultGroupFunc := dcgmNewDefaultGroupFunc
	originalGetSupportedDevices := getSupportedDevicesForInventory
	t.Cleanup(func() {
		dcgmInitFunc = originalDCGMInitFunc
		dcgmNewDefaultGroupFunc = originalDCGMNewDefaultGroupFunc
		getSupportedDevicesForInventory = originalGetSupportedDevices
	})

	cleanupCalled := false
	dcgmInitFunc = func(_ dcgmendpoint.Candidate) (func(), error) {
		return func() {
			cleanupCalled = true
		}, nil
	}
	expectedErr := errors.New("enumeration failed")
	getSupportedDevicesForInventory = func() ([]uint, error) {
		return nil, expectedErr
	}
	dcgmNewDefaultGroupFunc = func(string) (dcgm.GroupHandle, error) {
		t.Fatal("DCGM group created before device enumeration succeeded")
		return dcgm.GroupHandle{}, nil
	}

	inst, err := newConnectedInstance("inventory-enumeration-failure")
	if !errors.Is(err, expectedErr) {
		t.Fatalf("newConnectedInstance() error = %v, want %v", err, expectedErr)
	}
	if inst != nil {
		t.Fatalf("newConnectedInstance() = %v, want nil", inst)
	}
	if !cleanupCalled {
		t.Fatal("expected DCGM cleanup after device enumeration failure")
	}
}

func TestNewConnectedInstanceRejectsRestartRequiredInventoryError(t *testing.T) {
	originalDCGMInitFunc := dcgmInitFunc
	originalDCGMNewDefaultGroupFunc := dcgmNewDefaultGroupFunc
	originalGetSupportedDevices := getSupportedDevicesForInventory
	originalGetLatestValues := getLatestInventoryValues
	t.Cleanup(func() {
		dcgmInitFunc = originalDCGMInitFunc
		dcgmNewDefaultGroupFunc = originalDCGMNewDefaultGroupFunc
		getSupportedDevicesForInventory = originalGetSupportedDevices
		getLatestInventoryValues = originalGetLatestValues
	})

	cleanupCalled := false
	dcgmInitFunc = func(_ dcgmendpoint.Candidate) (func(), error) {
		return func() { cleanupCalled = true }, nil
	}
	getSupportedDevicesForInventory = func() ([]uint, error) {
		return []uint{3}, nil
	}
	getLatestInventoryValues = func([]dcgm.GroupEntityPair, []dcgm.Short, uint) ([]dcgm.FieldValue_v2, error) {
		return nil, fmt.Errorf("inventory query failed with error code %d", dcgm.DCGM_ST_CONNECTION_NOT_VALID)
	}
	dcgmNewDefaultGroupFunc = func(string) (dcgm.GroupHandle, error) {
		t.Fatal("DCGM group created for an unusable candidate session")
		return dcgm.GroupHandle{}, nil
	}

	inst, err := newConnectedInstance("inventory-session-failure")
	if !IsRestartRequired(err) {
		t.Fatalf("newConnectedInstance() error = %v, want restart-required error", err)
	}
	if inst != nil {
		t.Fatalf("newConnectedInstance() = %v, want nil", inst)
	}
	if !cleanupCalled {
		t.Fatal("expected DCGM cleanup after restart-required inventory failure")
	}
}

func TestNewInitializedInstanceReturnsNoOpOnDeviceEnumerationFailure(t *testing.T) {
	originalNewConnectedInstanceFunc := newConnectedInstanceFunc
	t.Cleanup(func() {
		newConnectedInstanceFunc = originalNewConnectedInstanceFunc
	})

	expectedErr := errors.New("enumeration failed")
	newConnectedInstanceFunc = func() (Instance, error) {
		return nil, expectedErr
	}

	inst, err := newInitializedInstance()
	if err != nil {
		t.Fatalf("newInitializedInstance() error = %v, want nil", err)
	}
	if inst == nil || inst.DCGMExists() {
		t.Fatalf("newInitializedInstance() = %v, want no-op instance", inst)
	}
}

func TestNewInitializedInstanceWithGroupNameReturnsNoOpOnDeviceEnumerationFailure(t *testing.T) {
	originalNewConnectedInstanceWithGroupNameFunc := newConnectedInstanceWithGroupNameFunc
	t.Cleanup(func() {
		newConnectedInstanceWithGroupNameFunc = originalNewConnectedInstanceWithGroupNameFunc
	})

	expectedErr := errors.New("enumeration failed")
	newConnectedInstanceWithGroupNameFunc = func(string) (Instance, error) {
		return nil, expectedErr
	}

	inst, err := newInitializedInstanceWithGroupName("inventory-enumeration-failure")
	if err != nil {
		t.Fatalf("newInitializedInstanceWithGroupName() error = %v, want nil", err)
	}
	if inst == nil || inst.DCGMExists() {
		t.Fatalf("newInitializedInstanceWithGroupName() = %v, want no-op instance", inst)
	}
}

func TestFieldValueCacheRetriesOnlyIncompleteDeviceInventory(t *testing.T) {
	originalGetSupportedDevices := getSupportedDevicesForInventory
	originalGetLatestValues := getLatestInventoryValues
	t.Cleanup(func() {
		getSupportedDevicesForInventory = originalGetSupportedDevices
		getLatestInventoryValues = originalGetLatestValues
	})

	queryCount := 0
	getSupportedDevicesForInventory = func() ([]uint, error) {
		return []uint{3}, nil
	}
	getLatestInventoryValues = func([]dcgm.GroupEntityPair, []dcgm.Short, uint) ([]dcgm.FieldValue_v2, error) {
		queryCount++
		uuid := stringField(3, dcgm.DCGM_FI_DEV_UUID, "GPU-refreshed")
		if queryCount == 1 {
			uuid.Status = dcgm.DCGM_ST_NO_DATA
		}
		return []dcgm.FieldValue_v2{
			uuid,
		}, nil
	}

	devices, complete, err := queryDeviceInventory()
	if err != nil {
		t.Fatalf("queryDeviceInventory() error = %v", err)
	}
	if complete {
		t.Fatal("queryDeviceInventory() complete = true after DCGM_ST_NO_DATA, want false")
	}
	getSupportedDevicesForInventory = func() ([]uint, error) {
		t.Fatal("inventory enrichment retry re-enumerated devices")
		return nil, nil
	}

	inst := &instance{
		dcgmExists: true,
		inventory:  newDeviceInventory(devices, complete),
	}
	fieldCache := NewFieldValueCache(context.Background(), inst, time.Second)
	if err := fieldCache.Poll(); err != nil {
		t.Fatalf("first Poll() error = %v", err)
	}
	if err := fieldCache.Poll(); err != nil {
		t.Fatalf("second Poll() error = %v", err)
	}
	if queryCount != 2 {
		t.Fatalf("inventory query count = %d, want 2", queryCount)
	}

	want := []DeviceInfo{{ID: 3, UUID: "GPU-refreshed", MinorNumber: -1}}
	if got := inst.GetDevices(); !slices.Equal(got, want) {
		t.Fatalf("GetDevices() = %+v, want %+v", got, want)
	}
}

func TestInstanceRetainsPartialInventoryWhenRetryFails(t *testing.T) {
	originalGetSupportedDevices := getSupportedDevicesForInventory
	originalGetLatestValues := getLatestInventoryValues
	t.Cleanup(func() {
		getSupportedDevicesForInventory = originalGetSupportedDevices
		getLatestInventoryValues = originalGetLatestValues
	})

	expectedErr := errors.New("field query failed")
	getSupportedDevicesForInventory = func() ([]uint, error) {
		t.Fatal("inventory enrichment retry re-enumerated devices")
		return nil, nil
	}
	getLatestInventoryValues = func([]dcgm.GroupEntityPair, []dcgm.Short, uint) ([]dcgm.FieldValue_v2, error) {
		return nil, expectedErr
	}

	want := []DeviceInfo{{ID: 3, MinorNumber: -1}}
	inst := &instance{
		dcgmExists: true,
		inventory:  newDeviceInventory(want, false),
	}
	if err := inst.enrichDeviceInventoryIfIncomplete(); !errors.Is(err, expectedErr) {
		t.Fatalf("enrichDeviceInventoryIfIncomplete() error = %v, want %v", err, expectedErr)
	}
	if got := inst.GetDevices(); !slices.Equal(got, want) {
		t.Fatalf("GetDevices() = %+v, want retained inventory %+v", got, want)
	}
}

func TestInstance(t *testing.T) {
	inst, err := New()
	if err != nil {
		t.Fatalf("failed to create instance: %v", err)
	}
	defer inst.Shutdown()

	if !inst.DCGMExists() {
		t.Logf("DCGM not available, skipping detailed tests")
		return
	}

	// Test health check with a system
	err = inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Logf("failed to add health watch: %v", err)
	} else {
		health, incidents, err := inst.HealthCheck(dcgm.DCGM_HEALTH_WATCH_PCIE)
		if err != nil {
			t.Logf("health check failed: %v", err)
		} else {
			t.Logf("health: %v, incidents: %d", health, len(incidents))
		}
	}
}

func TestNoOpInstance(t *testing.T) {
	inst := NewNoOp()

	// Verify no-op behavior
	if inst.DCGMExists() {
		t.Errorf("no-op instance should return false for DCGMExists()")
	}

	// Test HealthCheck returns PASS with no error (graceful degradation)
	health, incidents, err := inst.HealthCheck(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Errorf("no-op instance should not return error for HealthCheck(): %v", err)
	}
	if health != dcgm.DCGM_HEALTH_RESULT_PASS {
		t.Errorf("no-op instance should return PASS (assume healthy), got %v", health)
	}
	if incidents != nil {
		t.Errorf("no-op instance should return nil incidents, got %v", incidents)
	}

	if err := inst.Shutdown(); err != nil {
		t.Errorf("no-op instance should not return error for Shutdown(): %v", err)
	}
}

func TestInstanceWhenDCGMNotAvailable(t *testing.T) {
	// When DCGM is not available, New() should return a no-op instance
	// without error
	inst, err := New()
	if err != nil {
		t.Fatalf("New() should not return error even when DCGM is not available: %v", err)
	}

	// The instance should be valid (either real or no-op)
	if inst == nil {
		t.Fatal("instance should not be nil")
	}

	// Should be safe to call methods on the instance
	_ = inst.DCGMExists()
	_ = inst.Shutdown()
}

func TestNewWithContextReturnsNoOpOnTimeout(t *testing.T) {
	originalNewInstanceFunc := newInstanceFunc
	originalNewConnectedInstanceFunc := newConnectedInstanceFunc
	defer func() {
		newInstanceFunc = originalNewInstanceFunc
		newConnectedInstanceFunc = originalNewConnectedInstanceFunc
	}()
	reconnectEntered := make(chan struct{})
	signalReconnect := sync.OnceFunc(func() { close(reconnectEntered) })
	newConnectedInstanceFunc = func() (Instance, error) {
		signalReconnect()
		return nil, errors.New("dcgm unavailable for reconnect test")
	}

	blocker := make(chan struct{})
	lateInstance := newShutdownTrackingInstance()
	newInstanceFunc = func() (Instance, error) {
		<-blocker
		return lateInstance, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	inst, err := NewWithContext(ctx)
	if err != nil {
		t.Fatalf("NewWithContext() returned error: %v", err)
	}
	defer inst.Shutdown()
	if inst == nil {
		t.Fatal("instance should not be nil")
	}
	if inst.DCGMExists() {
		t.Fatalf("expected no-op instance after timeout")
	}

	// A timed-out Go waiter cannot cancel the original native call. No fresh
	// initialization may start until that call returns and releases its owner.
	select {
	case <-reconnectEntered:
		t.Fatal("background initialization overlapped the timed-out native call")
	default:
	}
	close(blocker)
	select {
	case <-reconnectEntered:
	case <-time.After(time.Second):
		t.Fatal("background reconnect did not resume after native cleanup")
	}
	select {
	case <-lateInstance.shutdownCh:
	case <-time.After(time.Second):
		t.Fatal("late DCGM instance was not shut down")
	}
}

func TestNewOnceWithContextReturnsInitializedInstanceWithoutWrapping(t *testing.T) {
	originalNewInstanceFunc := newInstanceFunc
	defer func() {
		newInstanceFunc = originalNewInstanceFunc
	}()

	expected := newMockTrackingInstance()
	newInstanceFunc = func() (Instance, error) {
		return expected, nil
	}

	inst, err := NewOnceWithContextAndGroupName(context.Background(), defaultDCGMGroupName)
	if err != nil {
		t.Fatalf("NewOnceWithContextAndGroupName() returned error: %v", err)
	}
	if inst != expected {
		t.Fatalf("expected one-shot constructor to return the initialized instance directly, got %T", inst)
	}
}

func TestNewOnceWithContextReturnsNoOpAndCleansUpLateInstance(t *testing.T) {
	originalNewInstanceFunc := newInstanceFunc
	defer func() {
		newInstanceFunc = originalNewInstanceFunc
	}()

	blocker := make(chan struct{})
	lateInstance := newShutdownTrackingInstance()
	newInstanceFunc = func() (Instance, error) {
		<-blocker
		return lateInstance, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	inst, err := NewOnceWithContextAndGroupName(ctx, defaultDCGMGroupName)
	if err != nil {
		t.Fatalf("NewOnceWithContextAndGroupName() returned error: %v", err)
	}
	if inst == nil || inst.DCGMExists() {
		t.Fatalf("expected no-op instance after timeout")
	}

	close(blocker)
	select {
	case <-lateInstance.shutdownCh:
	case <-time.After(time.Second):
		t.Fatal("late one-shot DCGM instance was not shut down")
	}
}

func TestReconnectingInstanceReplaysDeferredState(t *testing.T) {
	original := newConnectedInstanceFunc
	defer func() { newConnectedInstanceFunc = original }()
	mock := newMockTrackingInstance()
	newConnectedInstanceFunc = func() (Instance, error) { return mock, nil }
	inst := recoveryTestInstance(NewNoOp())
	require.NoError(t, inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE))
	fields := []dcgm.Short{dcgm.DCGM_FI_DEV_FB_FREE, dcgm.DCGM_FI_DEV_FB_USED}
	require.NoError(t, inst.AddFieldsToWatch(fields))
	require.NoError(t, inst.AddEntityToGroup(3))
	stop := runRecoveryWorker(t, inst)
	defer stop()
	require.Eventually(t, inst.DCGMExists, time.Second, time.Millisecond)
	require.Equal(t, dcgm.DCGM_HEALTH_WATCH_PCIE, mock.watchedSystems)
	require.Contains(t, mock.entities, uint(3))
	require.Len(t, mock.watchedFields, len(fields))
	for _, field := range fields {
		require.Contains(t, mock.watchedFields, field)
	}
}

func TestReconnectingInstanceRetriesDeviceEnumerationFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := newConnectedInstanceFunc
		defer func() { newConnectedInstanceFunc = original }()
		expectedErr := errors.New("enumeration failed")
		wantDevices := []DeviceInfo{{ID: 3, UUID: "GPU-reconnected"}}
		connected := newMockTrackingInstance()
		connected.devices = wantDevices
		firstAttempt := make(chan struct{})
		attempts := 0
		newConnectedInstanceFunc = func() (Instance, error) {
			attempts++
			if attempts == 1 {
				close(firstAttempt)
				return nil, expectedErr
			}
			return connected, nil
		}
		inst := recoveryTestInstance(NewNoOp())
		stop := runRecoveryWorker(t, inst)
		defer stop()
		<-firstAttempt
		require.False(t, inst.DCGMExists(), "failed enumeration must not publish a session")
		inst.wake()
		synctest.Wait()
		require.False(t, inst.DCGMExists(), "wake must respect the retry interval")
		time.Sleep(inst.reconnectInterval)
		synctest.Wait()
		require.True(t, inst.DCGMExists())
		require.Equal(t, wantDevices, inst.GetDevices())
	})
}

func TestReconnectingInstanceReturnsDeferredWatchedFields(t *testing.T) {
	reconnectingInst := Instance(recoveryTestInstance(NewNoOp()))

	fields := []dcgm.Short{dcgm.DCGM_FI_DEV_FB_FREE, dcgm.DCGM_FI_DEV_FB_USED}
	if err := reconnectingInst.AddFieldsToWatch(fields); err != nil {
		t.Fatalf("AddFieldsToWatch() failed: %v", err)
	}

	gotFields := reconnectingInst.GetWatchedFields()
	if len(gotFields) != len(fields) {
		t.Fatalf("expected %d watched fields, got %d", len(fields), len(gotFields))
	}

	gotSet := make(map[dcgm.Short]struct{}, len(gotFields))
	for _, field := range gotFields {
		gotSet[field] = struct{}{}
	}
	for _, field := range fields {
		if _, ok := gotSet[field]; !ok {
			t.Fatalf("expected watched field %d in deferred state", field)
		}
	}
}

func TestReconnectingInstanceInvokesReconnectCallbacks(t *testing.T) {
	original := newConnectedInstanceFunc
	defer func() { newConnectedInstanceFunc = original }()
	newConnectedInstanceFunc = func() (Instance, error) { return newMockTrackingInstance(), nil }
	inst := recoveryTestInstance(NewNoOp())
	var callbackCount atomic.Int32
	inst.RegisterReconnectCallback(func() { callbackCount.Add(1) })
	stop := runRecoveryWorker(t, inst)
	defer stop()
	require.Eventually(t, inst.DCGMExists, time.Second, time.Millisecond)
	require.Equal(t, int32(1), callbackCount.Load())
}

func TestReconnectingInstanceDoesNotDropRegistrationsDuringReplay(t *testing.T) {
	original := newConnectedInstanceFunc
	defer func() { newConnectedInstanceFunc = original }()
	mock := newBlockingReplayMockInstance()
	newConnectedInstanceFunc = func() (Instance, error) { return mock, nil }
	inst := recoveryTestInstance(NewNoOp())
	require.NoError(t, inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE))
	stop := runRecoveryWorker(t, inst)
	defer stop()
	resume := sync.OnceFunc(func() { close(mock.unblockFirstAddHealth) })
	defer resume()
	<-mock.firstAddHealthStarted
	addErr := make(chan error, 1)
	go func() { addErr <- inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_THERMAL) }()
	select {
	case err := <-addErr:
		t.Fatalf("registration returned before replay finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	resume()
	require.NoError(t, <-addErr)
	require.Eventually(t, inst.DCGMExists, time.Second, time.Millisecond)
	require.Equal(t, dcgm.DCGM_HEALTH_WATCH_PCIE|dcgm.DCGM_HEALTH_WATCH_THERMAL, mock.watchedSystems)
}

func TestReconnectingInstanceAbortsInFlightReconnectOnShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := newConnectedInstanceFunc
		defer func() { newConnectedInstanceFunc = original }()
		started, release := make(chan struct{}), make(chan struct{})
		resume := sync.OnceFunc(func() { close(release) })
		candidate := newShutdownTrackingInstance()
		newConnectedInstanceFunc = func() (Instance, error) {
			close(started)
			<-release
			return candidate, nil
		}
		inst := recoveryTestInstance(NewNoOp())
		stop := runRecoveryWorker(t, inst)
		defer stop()
		defer resume()
		<-started
		shutdown := make(chan error, 1)
		go func() { shutdown <- inst.Shutdown() }()
		synctest.Wait()
		require.ErrorIs(t, ConnectionError(inst), ErrDCGMUnavailable)
		require.Empty(t, shutdown, "shutdown must wait for the initializing candidate")
		time.Sleep(dcgmShutdownTimeout)
		synctest.Wait()
		require.ErrorIs(t, <-shutdown, context.DeadlineExceeded)
		select {
		case <-candidate.shutdownCh:
			t.Fatal("shutdown released a candidate still being initialized")
		default:
		}
		resume()
		stop()
		select {
		case <-candidate.shutdownCh:
		default:
			t.Fatal("worker did not clean up the candidate after shutdown")
		}
		inst.lifecycleMu.Lock()
		defer inst.lifecycleMu.Unlock()
		require.Nil(t, inst.current, "a late candidate must not be published after shutdown")
	})
}

func TestNewWithContextReturnsUnderlyingError(t *testing.T) {
	originalNewInstanceFunc := newInstanceFunc
	defer func() {
		newInstanceFunc = originalNewInstanceFunc
	}()

	expectedErr := errors.New("boom")
	newInstanceFunc = func() (Instance, error) {
		return nil, expectedErr
	}

	inst, err := NewWithContext(context.Background())
	if !errors.Is(err, expectedErr) {
		t.Fatalf("expected error %v, got %v", expectedErr, err)
	}
	if inst != nil {
		t.Fatalf("expected nil instance on error")
	}
}

func TestAddHealthWatch(t *testing.T) {
	inst, err := New()
	if err != nil {
		t.Fatalf("failed to create instance: %v", err)
	}
	defer inst.Shutdown()

	if !inst.DCGMExists() {
		t.Skip("DCGM not available, skipping test")
	}

	// Test adding a single health watch
	err = inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Errorf("AddHealthWatch(PCIE) failed: %v", err)
	}

	// Test adding another health watch (should OR together)
	err = inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_THERMAL)
	if err != nil {
		t.Errorf("AddHealthWatch(THERMAL) failed: %v", err)
	}

	// Verify the systems are tracked
	realInst := inst.(*instance)
	realInst.watchedSystemsMu.Lock()
	watchedSystems := realInst.watchedSystems
	realInst.watchedSystemsMu.Unlock()

	expectedSystems := dcgm.DCGM_HEALTH_WATCH_PCIE | dcgm.DCGM_HEALTH_WATCH_THERMAL
	if watchedSystems != expectedSystems {
		t.Errorf("expected watched systems to be 0x%x, got 0x%x", expectedSystems, watchedSystems)
	}
}

func TestRemoveHealthWatch(t *testing.T) {
	inst, err := New()
	if err != nil {
		t.Fatalf("failed to create instance: %v", err)
	}
	defer inst.Shutdown()

	if !inst.DCGMExists() {
		t.Skip("DCGM not available, skipping test")
	}

	// Add multiple health watches
	err = inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE | dcgm.DCGM_HEALTH_WATCH_THERMAL | dcgm.DCGM_HEALTH_WATCH_POWER)
	if err != nil {
		t.Fatalf("AddHealthWatch failed: %v", err)
	}

	// Remove one health watch
	err = inst.RemoveHealthWatch(dcgm.DCGM_HEALTH_WATCH_THERMAL)
	if err != nil {
		t.Errorf("RemoveHealthWatch(THERMAL) failed: %v", err)
	}

	// Verify the system was removed
	realInst := inst.(*instance)
	realInst.watchedSystemsMu.Lock()
	watchedSystems := realInst.watchedSystems
	realInst.watchedSystemsMu.Unlock()

	expectedSystems := dcgm.DCGM_HEALTH_WATCH_PCIE | dcgm.DCGM_HEALTH_WATCH_POWER
	if watchedSystems != expectedSystems {
		t.Errorf("expected watched systems to be 0x%x after removal, got 0x%x", expectedSystems, watchedSystems)
	}

	// Remove all remaining watches
	err = inst.RemoveHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE | dcgm.DCGM_HEALTH_WATCH_POWER)
	if err != nil {
		t.Errorf("RemoveHealthWatch failed: %v", err)
	}

	// Verify all systems removed
	realInst.watchedSystemsMu.Lock()
	watchedSystems = realInst.watchedSystems
	realInst.watchedSystemsMu.Unlock()

	if watchedSystems != 0 {
		t.Errorf("expected all systems to be removed (0), got 0x%x", watchedSystems)
	}
}

func TestHealthCheck(t *testing.T) {
	inst, err := New()
	if err != nil {
		t.Fatalf("failed to create instance: %v", err)
	}
	defer inst.Shutdown()

	if !inst.DCGMExists() {
		t.Skip("DCGM not available, skipping test")
	}

	// Add a health watch before checking
	err = inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Fatalf("AddHealthWatch failed: %v", err)
	}

	// Perform health check for PCIE system
	health, incidents, err := inst.HealthCheck(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Errorf("HealthCheck() failed: %v", err)
	}

	// Verify response is valid
	t.Logf("Health result: %v", health)
	t.Logf("Number of incidents: %d", len(incidents))
}

func TestHealthCheckCaching(t *testing.T) {
	// Note: Caching is now handled by DCGMHealthCache, not by the instance.
	// This test now verifies that direct HealthCheck calls work correctly.
	inst, err := New()
	if err != nil {
		t.Fatalf("failed to create instance: %v", err)
	}
	defer inst.Shutdown()

	if !inst.DCGMExists() {
		t.Skip("DCGM not available, skipping test")
	}

	// Add a health watch
	err = inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Fatalf("AddHealthWatch failed: %v", err)
	}

	// First call - should perform actual check and parse
	// Make multiple HealthCheck calls and verify they work correctly
	// Note: Each call now performs a fresh DCGM API call since caching is in DCGMHealthCache
	health1, incidents1, err := inst.HealthCheck(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Fatalf("first HealthCheck() failed: %v", err)
	}
	t.Logf("First call - Health: %v, incidents: %d", health1, len(incidents1))

	// Second call
	health2, incidents2, err := inst.HealthCheck(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Fatalf("second HealthCheck() failed: %v", err)
	}
	t.Logf("Second call - Health: %v, incidents: %d", health2, len(incidents2))

	// Third call
	health3, incidents3, err := inst.HealthCheck(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Fatalf("third HealthCheck() failed: %v", err)
	}
	t.Logf("Third call - Health: %v, incidents: %d", health3, len(incidents3))
}

func TestHealthCheckConcurrency(t *testing.T) {
	// Test concurrent HealthCheck calls
	inst, err := New()
	if err != nil {
		t.Fatalf("failed to create instance: %v", err)
	}
	defer inst.Shutdown()

	if !inst.DCGMExists() {
		t.Skip("DCGM not available, skipping test")
	}

	// Add a health watch
	err = inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Fatalf("AddHealthWatch failed: %v", err)
	}

	// Launch multiple goroutines calling HealthCheck simultaneously
	const numGoroutines = 10
	var wg sync.WaitGroup
	errChan := make(chan error, numGoroutines)

	wg.Add(numGoroutines)
	for i := 0; i < numGoroutines; i++ {
		go func(id int) {
			defer wg.Done()
			_, _, err := inst.HealthCheck(dcgm.DCGM_HEALTH_WATCH_PCIE)
			if err != nil {
				errChan <- err
			}
		}(i)
	}

	wg.Wait()
	close(errChan)

	// Check for any errors
	for err := range errChan {
		t.Errorf("concurrent HealthCheck() failed: %v", err)
	}

	t.Logf("Successfully performed %d concurrent health checks", numGoroutines)
}

func TestNoOpInstanceNewMethods(t *testing.T) {
	inst := NewNoOp()

	// Test AddHealthWatch is a no-op (returns nil, does nothing)
	err := inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Errorf("no-op instance AddHealthWatch should return nil (graceful no-op): %v", err)
	}

	// Test RemoveHealthWatch is a no-op (returns nil, does nothing)
	err = inst.RemoveHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Errorf("no-op instance RemoveHealthWatch should return nil (graceful no-op): %v", err)
	}

	// Test HealthCheck returns PASS with no error (DCGM unavailable = can't check = assume healthy)
	health, incidents, err := inst.HealthCheck(dcgm.DCGM_HEALTH_WATCH_PCIE)
	if err != nil {
		t.Errorf("no-op instance HealthCheck should not return error: %v", err)
	}
	if health != dcgm.DCGM_HEALTH_RESULT_PASS {
		t.Errorf("no-op instance should return PASS (assume healthy when can't check), got %v", health)
	}
	if incidents != nil {
		t.Errorf("no-op instance should return nil incidents, got %v", incidents)
	}
}

func TestHealthCheckMultipleSystems(t *testing.T) {
	inst, err := New()
	if err != nil {
		t.Fatalf("failed to create instance: %v", err)
	}
	defer inst.Shutdown()

	if !inst.DCGMExists() {
		t.Skip("DCGM not available, skipping test")
	}

	// Add multiple health watches
	err = inst.AddHealthWatch(dcgm.DCGM_HEALTH_WATCH_PCIE | dcgm.DCGM_HEALTH_WATCH_THERMAL | dcgm.DCGM_HEALTH_WATCH_POWER)
	if err != nil {
		t.Fatalf("AddHealthWatch failed: %v", err)
	}

	// Check each system - they should all share the same cached DCGM call
	// but get parsed results for their specific system
	systems := []struct {
		name   string
		system dcgm.HealthSystem
	}{
		{"PCIE", dcgm.DCGM_HEALTH_WATCH_PCIE},
		{"THERMAL", dcgm.DCGM_HEALTH_WATCH_THERMAL},
		{"POWER", dcgm.DCGM_HEALTH_WATCH_POWER},
	}

	for _, sys := range systems {
		health, incidents, err := inst.HealthCheck(sys.system)
		if err != nil {
			t.Errorf("HealthCheck(%s) failed: %v", sys.name, err)
		}
		t.Logf("%s: health=%v, incidents=%d", sys.name, health, len(incidents))
	}
}

type mockTrackingInstance struct {
	watchedSystems dcgm.HealthSystem
	watchedFields  map[dcgm.Short]struct{}
	entities       map[uint]struct{}
	devices        []DeviceInfo
}

func newMockTrackingInstance() *mockTrackingInstance {
	return &mockTrackingInstance{
		watchedFields: make(map[dcgm.Short]struct{}),
		entities:      make(map[uint]struct{}),
	}
}

func (m *mockTrackingInstance) DCGMExists() bool { return true }
func (m *mockTrackingInstance) AddEntityToGroup(entityID uint) error {
	m.entities[entityID] = struct{}{}
	return nil
}
func (m *mockTrackingInstance) AddHealthWatch(system dcgm.HealthSystem) error {
	m.watchedSystems |= system
	return nil
}
func (m *mockTrackingInstance) RemoveHealthWatch(system dcgm.HealthSystem) error {
	m.watchedSystems &^= system
	return nil
}
func (m *mockTrackingInstance) HealthCheck(system dcgm.HealthSystem) (dcgm.HealthResult, []dcgm.Incident, error) {
	return dcgm.DCGM_HEALTH_RESULT_PASS, nil, nil
}
func (m *mockTrackingInstance) AddFieldsToWatch(fields []dcgm.Short) error {
	for _, field := range fields {
		m.watchedFields[field] = struct{}{}
	}
	return nil
}
func (m *mockTrackingInstance) GetWatchedFields() []dcgm.Short {
	fields := make([]dcgm.Short, 0, len(m.watchedFields))
	for field := range m.watchedFields {
		fields = append(fields, field)
	}
	return fields
}
func (m *mockTrackingInstance) RemoveFieldsFromWatch(fields []dcgm.Short) error {
	for _, field := range fields {
		delete(m.watchedFields, field)
	}
	return nil
}
func (m *mockTrackingInstance) GetLatestValuesForFields(deviceID uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
	return nil, nil
}
func (m *mockTrackingInstance) GetGroupHandle() dcgm.GroupHandle { return dcgm.GroupHandle{} }
func (m *mockTrackingInstance) GetDevices() []DeviceInfo         { return slices.Clone(m.devices) }
func (m *mockTrackingInstance) Shutdown() error                  { return nil }

type shutdownTrackingInstance struct {
	*mockTrackingInstance
	shutdownOnce sync.Once
	shutdownCh   chan struct{}
}

func newShutdownTrackingInstance() *shutdownTrackingInstance {
	return &shutdownTrackingInstance{
		mockTrackingInstance: newMockTrackingInstance(),
		shutdownCh:           make(chan struct{}),
	}
}

func (m *shutdownTrackingInstance) Shutdown() error {
	m.shutdownOnce.Do(func() {
		close(m.shutdownCh)
	})
	return nil
}

type blockingReplayMockInstance struct {
	*mockTrackingInstance
	firstAddHealthStarted chan struct{}
	unblockFirstAddHealth chan struct{}
	blockFirstAddHealth   sync.Once
}

func newBlockingReplayMockInstance() *blockingReplayMockInstance {
	return &blockingReplayMockInstance{
		mockTrackingInstance:  newMockTrackingInstance(),
		firstAddHealthStarted: make(chan struct{}),
		unblockFirstAddHealth: make(chan struct{}),
	}
}

func (m *blockingReplayMockInstance) AddHealthWatch(system dcgm.HealthSystem) error {
	m.blockFirstAddHealth.Do(func() {
		close(m.firstAddHealthStarted)
		<-m.unblockFirstAddHealth
	})
	return m.mockTrackingInstance.AddHealthWatch(system)
}

// The read reference protects the library without pinning session publication.
type readReferenceInstance struct {
	Instance
	retained  int
	released  int
	retainErr error
}

func (i *readReferenceInstance) DCGMExists() bool { return true }
func (i *readReferenceInstance) retainLibraryForRead() (func(), error) {
	i.retained++
	return func() { i.released++ }, i.retainErr
}
func TestManagedReadLeaseUsesOwnersExistingReference(t *testing.T) {
	native := &readReferenceInstance{Instance: NewNoOp()}
	inst := recoveryTestInstance(native)
	stop := runRecoveryWorker(t, inst)
	defer stop()
	release, err := RetainLibraryForRead(inst)
	require.NoError(t, err)
	require.Zero(t, native.retained, "the managed owner already keeps its library loaded")
	release()
	release()
	require.Zero(t, native.released)
}

func TestNativeReadReferenceSurvivesOwnerShutdown(t *testing.T) {
	inst, err := newConnectedInstance("read-reference-test")
	if err != nil {
		t.Skipf("DCGM unavailable: %v", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = inst.Shutdown()
		}
	}()
	release, err := RetainLibraryForRead(inst)
	require.NoError(t, err)
	defer release()
	require.NoError(t, inst.Shutdown())
	closed = true
	// This native call remains safe after the owner's reference is released.
	// Without the retained reference, go-dcgm would already have called dlclose.
	_, err = dcgm.GetAllDeviceCount()
	require.NoError(t, err)
}

// A blocked read keeps its owner alive while logical invalidation stays responsive.
type blockingEntityReadOwner struct {
	readReferenceInstance
	entered chan struct{}
	resume  chan struct{}
}

func (i *blockingEntityReadOwner) GetLatestValuesForFields(uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
	close(i.entered)
	<-i.resume
	return []dcgm.FieldValue_v1{{FieldID: 100}}, nil
}

func (i *blockingEntityReadOwner) enrichDeviceInventoryIfIncomplete() error {
	close(i.entered)
	<-i.resume
	return nil
}

func TestEntityReadsAllowInvalidationAndBoundedShutdown(t *testing.T) {
	for _, query := range []string{"cached values", "inventory"} {
		for _, action := range []string{"reconnect", "shutdown"} {
			t.Run(query+"/"+action, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					native := newShutdownTrackingInstance()
					owner := &blockingEntityReadOwner{
						readReferenceInstance: readReferenceInstance{Instance: native},
						entered:               make(chan struct{}), resume: make(chan struct{}),
					}
					unblock := sync.OnceFunc(func() { close(owner.resume) })
					inst := recoveryTestInstance(owner)
					original := newConnectedInstanceFunc
					newConnectedInstanceFunc = func() (Instance, error) { return newMockTrackingInstance(), nil }
					defer func() { newConnectedInstanceFunc = original }()
					stop := runRecoveryWorker(t, inst)
					defer stop()
					defer unblock()
					read := make(chan error, 1)
					go func() {
						if query == "inventory" {
							read <- inst.enrichDeviceInventoryIfIncomplete()
						} else {
							_, err := inst.GetLatestValuesForFields(0, []dcgm.Short{100})
							read <- err
						}
					}()
					<-owner.entered
					completed := make(chan error, 1)
					go func() {
						if action == "reconnect" {
							ReportSessionError(inst, SessionGeneration(inst), errors.New("error code -21"))
							completed <- nil
						} else {
							completed <- inst.Shutdown()
						}
					}()
					synctest.Wait()
					require.ErrorIs(t, ConnectionError(inst), ErrDCGMUnavailable)
					if action == "reconnect" {
						require.NoError(t, <-completed)
					} else {
						require.Empty(t, completed, "shutdown must wait for the active native read")
						time.Sleep(dcgmShutdownTimeout)
						synctest.Wait()
						require.ErrorIs(t, <-completed, context.DeadlineExceeded)
					}
					select {
					case <-native.shutdownCh:
						t.Fatal("worker released the native owner before the read finished")
					default:
					}
					require.Zero(t, owner.retained, "managed reads need no extra native reference")
					unblock()
					require.ErrorIs(t, <-read, ErrDCGMUnavailable, "old native results must not escape invalidation")
					synctest.Wait()
					if action == "reconnect" {
						require.True(t, inst.DCGMExists())
					} else {
						stop()
					}
					select {
					case <-native.shutdownCh:
					default:
						t.Fatal("worker did not release the old native owner")
					}
				})
			})
		}
	}
}

func TestEntityReadAfterShutdownReturnsUnavailable(t *testing.T) {
	inst := recoveryTestInstance(newRecoveryTestOwner())
	stop := runRecoveryWorker(t, inst)
	defer stop()
	require.NoError(t, inst.Shutdown())
	_, err := ReadEntityValues(inst, dcgm.FE_CPU, 0, []dcgm.Short{1110})
	require.ErrorIs(t, err, ErrDCGMUnavailable)
}

func TestFixedReadReferenceFailureReleasesPartialReference(t *testing.T) {
	native := &readReferenceInstance{Instance: NewNoOp(), retainErr: fmt.Errorf("retain failed")}
	release, err := RetainLibraryForRead(native)
	require.EqualError(t, err, "retain failed")
	require.Nil(t, release)
	require.Equal(t, 1, native.retained)
	require.Equal(t, 1, native.released)
}
