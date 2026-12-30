// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dcgm

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	godcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"
)

// recoveryTestOwner exposes bounded test controls without loading libdcgm.
type recoveryTestOwner struct {
	*mockTrackingInstance
	read              func() ([]godcgm.FieldValue_v1, error)
	shutdownCh        chan struct{}
	once              sync.Once
	replayErr         error
	beforeHealthWatch func()
	beforeShutdown    func()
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
	if owner.beforeHealthWatch != nil {
		owner.beforeHealthWatch()
	}
	if owner.replayErr != nil {
		return owner.replayErr
	}
	return owner.mockTrackingInstance.AddHealthWatch(system)
}

func (owner *recoveryTestOwner) Shutdown() error {
	owner.once.Do(func() {
		if owner.beforeShutdown != nil {
			owner.beforeShutdown()
		}
		close(owner.shutdownCh)
	})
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
		workerDone:        make(chan struct{}),
		reconnectInterval: time.Hour,
		groupName:         defaultDCGMGroupName,
	}
}

// runRecoveryWorker starts the worker and waits for cleanup before restoring native hooks.
func runRecoveryWorker(t *testing.T, inst *reconnectingInstance) func() {
	t.Helper()
	go inst.reconnectLoop()
	return sync.OnceFunc(func() { require.NoError(t, inst.Shutdown()) })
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
	synctest.Test(t, func(t *testing.T) {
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
		synctest.Wait()
		require.False(t, inst.DCGMExists(), "wake must respect the retry interval")
		time.Sleep(inst.reconnectInterval)
		synctest.Wait()
		require.True(t, inst.DCGMExists())
		require.Equal(t, godcgm.DCGM_HEALTH_WATCH_THERMAL, healthy.watchedSystems)
		require.Contains(t, healthy.entities, uint(3))
		require.Contains(t, healthy.watchedFields, godcgm.Short(1200))
	})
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

func TestManagedShutdownBoundsReadDrainAndNativeCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := newRecoveryTestOwner()
		readStarted, releaseRead := make(chan struct{}), make(chan struct{})
		cleanupStarted, releaseCleanup := make(chan struct{}), make(chan struct{})
		resumeRead := sync.OnceFunc(func() { close(releaseRead) })
		resumeCleanup := sync.OnceFunc(func() { close(releaseCleanup) })
		owner.read = func() ([]godcgm.FieldValue_v1, error) {
			close(readStarted)
			<-releaseRead
			return nil, nil
		}
		owner.beforeShutdown = func() {
			close(cleanupStarted)
			<-releaseCleanup
		}
		inst := newReconnectingInstance(owner, time.Hour)
		defer func() {
			resumeRead()
			resumeCleanup()
			require.NoError(t, inst.Shutdown())
		}()
		readDone := make(chan error, 1)
		go func() {
			_, err := inst.GetLatestValuesForFields(0, []godcgm.Short{100})
			readDone <- err
		}()
		<-readStarted

		generation := SessionGeneration(inst)
		shutdownDone := make(chan error, 3)
		go func() { shutdownDone <- inst.Shutdown() }()
		synctest.Wait()
		require.False(t, inst.DCGMExists(), "invalidation must not wait for native reads")
		require.Equal(t, generation+1, SessionGeneration(inst))
		require.Empty(t, shutdownDone)
		time.Sleep(dcgmShutdownTimeout - time.Nanosecond)
		synctest.Wait()
		require.Empty(t, shutdownDone)
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		require.ErrorIs(t, <-shutdownDone, context.DeadlineExceeded)
		select {
		case <-cleanupStarted:
			t.Fatal("shutdown timeout started cleanup beneath the active read")
		default:
		}

		resumeRead()
		require.ErrorIs(t, <-readDone, ErrDCGMUnavailable)
		<-cleanupStarted
		go func() { shutdownDone <- inst.Shutdown() }()
		synctest.Wait()
		require.Empty(t, shutdownDone)
		time.Sleep(dcgmShutdownTimeout)
		synctest.Wait()
		require.ErrorIs(t, <-shutdownDone, context.DeadlineExceeded)
		select {
		case <-owner.shutdownCh:
			t.Fatal("shutdown timeout forced native cleanup to finish")
		default:
		}

		for range 3 {
			go func() { shutdownDone <- inst.Shutdown() }()
		}
		synctest.Wait()
		require.Empty(t, shutdownDone, "completion must follow the actual owner cleanup")
		resumeCleanup()
		synctest.Wait()
		for range 3 {
			require.NoError(t, <-shutdownDone)
		}
		select {
		case <-owner.shutdownCh:
		default:
			t.Fatal("shutdown returned before native cleanup")
		}
		completed := time.Now()
		for range 3 {
			require.NoError(t, inst.Shutdown())
		}
		require.Equal(t, completed, time.Now(), "completed shutdown must return immediately")
		require.Equal(t, generation+1, SessionGeneration(inst), "repeated shutdown must not change state")
	})
}

func TestConcurrentManagedShutdownCallsHaveIndependentTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := newRecoveryTestOwner()
		readStarted, releaseRead := make(chan struct{}), make(chan struct{})
		resume := sync.OnceFunc(func() { close(releaseRead) })
		owner.read = func() ([]godcgm.FieldValue_v1, error) {
			close(readStarted)
			<-releaseRead
			return nil, nil
		}
		inst := newReconnectingInstance(owner, time.Hour)
		defer func() { resume(); require.NoError(t, inst.Shutdown()) }()
		readDone := make(chan error, 1)
		go func() { _, err := inst.GetLatestValuesForFields(0, nil); readDone <- err }()
		<-readStarted
		first, second := make(chan error, 1), make(chan error, 1)
		go func() { first <- inst.Shutdown() }()
		synctest.Wait()
		time.Sleep(time.Second)
		go func() { second <- inst.Shutdown() }()
		synctest.Wait()
		time.Sleep(dcgmShutdownTimeout - time.Second)
		synctest.Wait()
		require.ErrorIs(t, <-first, context.DeadlineExceeded)
		require.Empty(t, second, "a later caller has its own timeout")
		time.Sleep(time.Second)
		synctest.Wait()
		require.ErrorIs(t, <-second, context.DeadlineExceeded)
		select {
		case <-owner.shutdownCh:
			t.Fatal("concurrent shutdown timeout released an active native owner")
		default:
		}
		resume()
		require.ErrorIs(t, <-readDone, ErrDCGMUnavailable)
		require.NoError(t, inst.Shutdown())
	})
}

func TestSessionRecoveryCooldownAfterSuccessfulReplacement(t *testing.T) {
	for _, failure := range []*godcgm.Error{{Code: godcgm.DCGM_ST_NOT_WATCHED}, {Code: godcgm.DCGM_ST_NOT_CONFIGURED}} {
		t.Run(fmt.Sprint(failure.Code), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				inst := recoveryTestInstance(newRecoveryTestOwner())
				inst.reconnectInterval = defaultDCGMReconnectInterval
				type attempt struct {
					started time.Time
					owner   *recoveryTestOwner
				}
				attempts := make(chan attempt, 4)
				original := newConnectedInstanceFunc
				newConnectedInstanceFunc = func() (Instance, error) {
					owner := newRecoveryTestOwner()
					attempts <- attempt{started: time.Now(), owner: owner}
					return owner, nil
				}
				defer func() { newConnectedInstanceFunc = original }()
				stop := runRecoveryWorker(t, inst)
				defer stop()

				started := time.Now()
				ReportSessionError(inst, SessionGeneration(inst), &godcgm.Error{Code: godcgm.DCGM_ST_CONNECTION_NOT_VALID})
				synctest.Wait()
				require.True(t, inst.DCGMExists())
				require.Len(t, attempts, 1)
				connected := <-attempts
				require.Equal(t, started, connected.started, "the first runtime replacement is immediate")

				for range 2 {
					completed := time.Now()
					ReportSessionError(inst, SessionGeneration(inst), failure)
					synctest.Wait()
					require.False(t, inst.DCGMExists())
					select {
					case <-connected.owner.shutdownCh:
					default:
						t.Fatal("cooldown delayed retirement of the failed owner")
					}
					for range 64 {
						inst.wake()
					}
					synctest.Wait()
					require.Empty(t, attempts, "wake notifications cannot bypass cooldown")
					time.Sleep(inst.reconnectInterval - time.Nanosecond)
					synctest.Wait()
					require.Empty(t, attempts)
					time.Sleep(time.Nanosecond)
					synctest.Wait()
					require.Len(t, attempts, 1)
					connected = <-attempts
					require.Equal(t, completed.Add(inst.reconnectInterval), connected.started)
					require.True(t, inst.DCGMExists())
				}
			})
		})
	}
}

func TestSessionRecoveryCooldownStartsAfterFailedAttemptCompletes(t *testing.T) {
	for _, stage := range []string{"initialization", "replay and cleanup"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const nativeDelay = 45 * time.Second
				inst := recoveryTestInstance(NewNoOp())
				inst.reconnectInterval = defaultDCGMReconnectInterval
				require.NoError(t, inst.AddHealthWatch(godcgm.DCGM_HEALTH_WATCH_PCIE))
				attempts := make(chan time.Time, 4)
				var count int
				completedAfter := nativeDelay
				if stage == "replay and cleanup" {
					completedAfter += 5 * time.Second
				}
				original := newConnectedInstanceFunc
				newConnectedInstanceFunc = func() (Instance, error) {
					attempts <- time.Now()
					count++
					if count > 1 {
						return newRecoveryTestOwner(), nil
					}
					failure := errors.New("replacement failed")
					if stage == "initialization" {
						time.Sleep(nativeDelay)
						return nil, failure
					}
					owner := newRecoveryTestOwner()
					owner.replayErr = failure
					owner.beforeHealthWatch = func() { time.Sleep(nativeDelay) }
					owner.beforeShutdown = func() { time.Sleep(5 * time.Second) }
					return owner, nil
				}
				defer func() { newConnectedInstanceFunc = original }()
				started := time.Now()
				stop := runRecoveryWorker(t, inst)
				defer stop()
				synctest.Wait()
				require.Len(t, attempts, 1)
				require.Equal(t, started, <-attempts, "the first startup attempt is immediate")
				for range 64 {
					inst.wake()
				}
				time.Sleep(completedAfter)
				synctest.Wait()
				require.False(t, inst.DCGMExists())
				require.Empty(t, attempts)
				for range 64 {
					inst.wake()
				}
				synctest.Wait()
				require.Empty(t, attempts)
				time.Sleep(inst.reconnectInterval - time.Nanosecond)
				synctest.Wait()
				require.Empty(t, attempts, "long attempts still receive a full cooldown after completion")
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				require.Len(t, attempts, 1)
				require.Equal(t, started.Add(completedAfter+inst.reconnectInterval), <-attempts)
				require.True(t, inst.DCGMExists())
			})
		})
	}
}

func TestSessionRecoveryShutdownInterruptsCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inst := recoveryTestInstance(NewNoOp())
		var attempts atomic.Int32
		original := newConnectedInstanceFunc
		newConnectedInstanceFunc = func() (Instance, error) {
			attempts.Add(1)
			return nil, errors.New("host engine unavailable")
		}
		defer func() { newConnectedInstanceFunc = original }()
		stop := runRecoveryWorker(t, inst)
		defer stop()
		synctest.Wait()
		require.Equal(t, int32(1), attempts.Load())
		started := time.Now()
		require.NoError(t, inst.Shutdown())
		require.Equal(t, started, time.Now(), "shutdown must not wait for cooldown expiry")
		require.Equal(t, int32(1), attempts.Load())
	})
}
