// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dcgm

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	godcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"
)

// recoveryTestOwner exposes bounded test controls without loading libdcgm.
type recoveryTestOwner struct {
	*mockTrackingInstance
	read       func() ([]godcgm.FieldValue_v1, error)
	shutdownCh chan struct{}
	once       sync.Once
	replayErr  error
}

func newRecoveryTestOwner() *recoveryTestOwner {
	return &recoveryTestOwner{mockTrackingInstance: newMockTrackingInstance(), shutdownCh: make(chan struct{})}
}

func (owner *recoveryTestOwner) GetLatestValuesForFields(uint, []godcgm.Short) ([]godcgm.FieldValue_v1, error) {
	if owner.read != nil {
		return owner.read()
	}
	return nil, nil
}

func (owner *recoveryTestOwner) AddHealthWatch(system godcgm.HealthSystem) error {
	if owner.replayErr != nil {
		return owner.replayErr
	}
	return owner.mockTrackingInstance.AddHealthWatch(system)
}

func (owner *recoveryTestOwner) Shutdown() error {
	owner.once.Do(func() { close(owner.shutdownCh) })
	return nil
}

// recoveryTestInstance lets a test register its watches before starting the worker.
func recoveryTestInstance(owner Instance) *reconnectingInstance {
	return &reconnectingInstance{
		current:           owner,
		generation:        7,
		watchedFields:     make(map[godcgm.Short]struct{}),
		groupEntities:     make(map[uint]struct{}),
		stopCh:            make(chan struct{}),
		wakeCh:            make(chan struct{}, 1),
		reconnectInterval: time.Hour,
		groupName:         defaultDCGMGroupName,
	}
}

// runRecoveryWorker waits for cleanup before a test restores native factory hooks.
func runRecoveryWorker(t *testing.T, inst *reconnectingInstance) func() {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		inst.reconnectLoop()
	}()
	return sync.OnceFunc(func() {
		require.NoError(t, inst.Shutdown())
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("recovery worker did not finish native cleanup")
		}
	})
}

func TestSessionRecoveryDrainsOldReadsBeforeFreshInitialization(t *testing.T) {
	old := newRecoveryTestOwner()
	old.devices = []DeviceInfo{{ID: 0, UUID: "GPU-before-reset"}}
	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(releaseRead) })
	old.read = func() ([]godcgm.FieldValue_v1, error) {
		close(readStarted)
		<-releaseRead
		return []godcgm.FieldValue_v1{{FieldID: 100}}, nil
	}
	inst := recoveryTestInstance(old)
	next := newRecoveryTestOwner()
	factoryEntered := make(chan struct{})
	originalFactory := newConnectedInstanceFunc
	newConnectedInstanceFunc = func() (Instance, error) {
		select {
		case <-old.shutdownCh:
		default:
			return nil, errors.New("fresh initialization preceded old native shutdown")
		}
		close(factoryEntered)
		return next, nil
	}
	defer func() { newConnectedInstanceFunc = originalFactory }()
	resetRan := make(chan struct{}, 2)
	inst.RegisterReconnectCallback(func() { resetRan <- struct{}{} })
	stop := runRecoveryWorker(t, inst)
	defer stop()
	defer resume()

	generation := SessionGeneration(inst)
	result := make(chan error, 1)
	go func() {
		_, err := inst.GetLatestValuesForFields(0, []godcgm.Short{100})
		result <- err
	}()
	<-readStarted

	// Reporting cannot wait for the session gate: setup callers can hold it.
	releaseGate := sync.OnceFunc(AcquireSession(inst))
	defer releaseGate()
	failure := &godcgm.Error{Code: godcgm.DCGM_ST_CONNECTION_NOT_VALID}
	ReportSessionError(inst, generation, failure)
	require.False(t, inst.DCGMExists())
	require.ErrorIs(t, ConnectionError(inst), failure)
	require.Equal(t, old.devices, inst.GetDevices())
	releaseGate()

	<-resetRan
	select {
	case <-factoryEntered:
		t.Fatal("new native initialization ran before old read finished")
	default:
	}
	select {
	case <-old.shutdownCh:
		t.Fatal("native owner was shut down beneath an in-flight call")
	default:
	}
	resume()
	require.ErrorIs(t, <-result, ErrDCGMUnavailable, "late success must not escape the retired session")
	require.Eventually(t, inst.DCGMExists, time.Second, time.Millisecond)
	require.Nil(t, ConnectionError(inst))
	require.Greater(t, SessionGeneration(inst), generation)
	<-resetRan

	ReportSessionError(inst, generation, failure)
	require.True(t, inst.DCGMExists(), "an old failure must not invalidate the replacement session")
}

func TestSessionRecoveryCoalescesFailuresAndRetainsFirstError(t *testing.T) {
	inst := recoveryTestInstance(newRecoveryTestOwner())
	originalFactory := newConnectedInstanceFunc
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var attempts atomic.Int32
	newConnectedInstanceFunc = func() (Instance, error) {
		attempts.Add(1)
		close(entered)
		<-release
		return newRecoveryTestOwner(), nil
	}
	defer func() { newConnectedInstanceFunc = originalFactory }()
	stop := runRecoveryWorker(t, inst)
	defer stop()
	defer resume()
	generation := SessionGeneration(inst)
	first := fmt.Errorf("health query: %w", &godcgm.Error{Code: godcgm.DCGM_ST_CONNECTION_NOT_VALID})
	ReportSessionError(inst, generation, first)
	<-entered
	snapshot := ConnectionError(inst)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { ReportSessionError(inst, generation, errors.New("error code -16")) })
	}
	wg.Wait()
	require.Same(t, snapshot, ConnectionError(inst), "retry/collector errors must not churn outage metadata")
	require.Equal(t, generation+1, SessionGeneration(inst))
	resume()
	require.Eventually(t, inst.DCGMExists, time.Second, time.Millisecond)
	require.Equal(t, int32(1), attempts.Load())
}

func TestSessionRecoveryRejectsIncompleteReplayAndRetries(t *testing.T) {
	inst := recoveryTestInstance(NewNoOp())
	require.NoError(t, inst.AddHealthWatch(godcgm.DCGM_HEALTH_WATCH_THERMAL))
	require.NoError(t, inst.AddFieldsToWatch([]godcgm.Short{100, 1200}))
	require.NoError(t, inst.AddEntityToGroup(3), "registrations during downtime remain deferred")
	broken, healthy := newRecoveryTestOwner(), newRecoveryTestOwner()
	broken.replayErr = errors.New("Setting not configured")
	original := newConnectedInstanceFunc
	attempts := 0
	newConnectedInstanceFunc = func() (Instance, error) {
		attempts++
		if attempts == 1 {
			return broken, nil
		}
		return healthy, nil
	}
	defer func() { newConnectedInstanceFunc = original }()
	stop := runRecoveryWorker(t, inst)
	defer stop()
	<-broken.shutdownCh
	require.False(t, inst.DCGMExists(), "a failed replay must not publish a partial session")
	inst.wake()
	require.Eventually(t, inst.DCGMExists, time.Second, time.Millisecond)
	require.Equal(t, godcgm.DCGM_HEALTH_WATCH_THERMAL, healthy.watchedSystems)
	require.Contains(t, healthy.entities, uint(3))
	require.Contains(t, healthy.watchedFields, godcgm.Short(1200))
}

func TestSessionRecoveryWorkerReconnectsAfterRuntimeFailure(t *testing.T) {
	old, next := newRecoveryTestOwner(), newRecoveryTestOwner()
	original := newConnectedInstanceFunc
	var attempts atomic.Int32
	newConnectedInstanceFunc = func() (Instance, error) { attempts.Add(1); return next, nil }
	defer func() { newConnectedInstanceFunc = original }()
	inst := recoveryTestInstance(old)
	recovered := make(chan struct{}, 2)
	inst.RegisterReconnectCallback(func() { recovered <- struct{}{} })
	stop := runRecoveryWorker(t, inst)
	defer stop()
	ReportSessionError(inst, SessionGeneration(inst), errors.New("error code -21"))
	for range 2 {
		select {
		case <-recovered:
		case <-time.After(2 * time.Second):
			t.Fatal("recovery worker did not finish runtime recovery")
		}
	}
	require.Eventually(t, inst.DCGMExists, time.Second, time.Millisecond)
	require.Equal(t, int32(1), attempts.Load())
}

func TestNonSessionErrorsDoNotRetireConnection(t *testing.T) {
	for _, code := range []int32{godcgm.DCGM_ST_TIMEOUT, godcgm.DCGM_ST_GPU_IS_LOST, godcgm.DCGM_ST_NO_DATA} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			inst := recoveryTestInstance(newRecoveryTestOwner())
			stop := runRecoveryWorker(t, inst)
			defer stop()
			generation := SessionGeneration(inst)
			ReportSessionError(inst, generation, fmt.Errorf("native error code %d", code))
			require.True(t, inst.DCGMExists())
			require.Equal(t, generation, SessionGeneration(inst))
		})
	}
}
