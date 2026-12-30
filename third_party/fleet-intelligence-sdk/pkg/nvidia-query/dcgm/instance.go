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
	"time"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	dcgmendpoint "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm/endpoint"
)

var _ Instance = &instance{}

const defaultDCGMReconnectInterval = 30 * time.Second
const defaultDCGMGroupName = "fleetint-default-health"

// nativeDrainWarningAfter bounds how long retirement waits silently. Expiry
// reports a stuck native call but never unloads its library or overlaps Init.
const nativeDrainWarningAfter = 30 * time.Second
const dcgmShutdownTimeout = 10 * time.Second

var dcgmReconnectInterval = defaultDCGMReconnectInterval
var errReconnectAborted = errors.New("dcgm reconnect aborted")

// nativeInitializationMu prevents a timed-out native initialization from
// overlapping a subsequent attempt. A Go deadline cannot cancel a C call.
var nativeInitializationMu sync.Mutex

// allHealthSystems lists all DCGM health systems
var allHealthSystems = []dcgm.HealthSystem{
	dcgm.DCGM_HEALTH_WATCH_PCIE,
	dcgm.DCGM_HEALTH_WATCH_NVLINK,
	dcgm.DCGM_HEALTH_WATCH_MEM,
	dcgm.DCGM_HEALTH_WATCH_INFOROM,
	dcgm.DCGM_HEALTH_WATCH_THERMAL,
	dcgm.DCGM_HEALTH_WATCH_POWER,
	dcgm.DCGM_HEALTH_WATCH_NVSWITCH_NONFATAL,
	dcgm.DCGM_HEALTH_WATCH_NVSWITCH_FATAL,
}

// Instance is the DCGM library connector interface.
type Instance interface {
	// DCGMExists returns true if DCGM is available.
	DCGMExists() bool

	// AddEntityToGroup adds an entity to the DCGM group.
	AddEntityToGroup(entityID uint) error

	// AddHealthWatch registers health systems to monitor.
	AddHealthWatch(system dcgm.HealthSystem) error

	// RemoveHealthWatch unregisters health systems.
	RemoveHealthWatch(system dcgm.HealthSystem) error

	// HealthCheck performs a health check for the specified system.
	HealthCheck(system dcgm.HealthSystem) (dcgm.HealthResult, []dcgm.Incident, error)

	// AddFieldsToWatch registers fields to be watched.
	AddFieldsToWatch(fields []dcgm.Short) error

	// GetWatchedFields returns all fields that have been registered.
	GetWatchedFields() []dcgm.Short

	// RemoveFieldsFromWatch unregisters fields from tracking.
	RemoveFieldsFromWatch(fields []dcgm.Short) error

	// GetLatestValuesForFields returns the latest field values for the specified device.
	// Note: This should primarily be used through FieldValueCache for better performance.
	GetLatestValuesForFields(deviceID uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error)

	// GetGroupHandle returns the DCGM group handle for use by components.
	GetGroupHandle() dcgm.GroupHandle

	// GetDevices returns the cached list of GPU devices.
	GetDevices() []DeviceInfo

	// Shutdown stops the instance. Managed instances immediately reject new
	// operations, then wait up to ten seconds for their recovery worker's cleanup.
	// Call without holding session or collector locks. A timeout never forces
	// native teardown; worker cleanup can continue while the process is alive.
	// A separate timed-out startup initializer is not owned by the worker and
	// is not covered by this wait.
	Shutdown() error
}

type reconnectCallbackRegistrar interface {
	RegisterReconnectCallback(callback func())
}

// AcquireSession prevents session replacement and native teardown until released.
// Call it before taking collector locks used by reconnect callbacks. A caller
// must not acquire it again before releasing it. Fixed instances need no gate.
func AcquireSession(instance Instance) func() {
	if locker, ok := instance.(interface{ AcquireSession() func() }); ok {
		return locker.AcquireSession()
	}
	return func() {}
}

// RetainLibraryForRead keeps the library loaded until a cached read finishes.
// Managed instances wait for these reads before shutting down their owner.
// Fixed instances use go-dcgm's reference count. No mutex is held across the read.
func RetainLibraryForRead(instance Instance) (func(), error) {
	if retainer, ok := instance.(interface{ retainLibraryForRead() (func(), error) }); ok {
		release, err := retainer.retainLibraryForRead()
		if err != nil && release != nil {
			release()
			release = nil
		}
		return release, err
	}
	return func() {}, nil
}

// retainLibraryForRead increments the reference count of an initialized library.
// The initialized owner keeps a reference alive, so Init does not reconnect.
func (inst *instance) retainLibraryForRead() (func(), error) { return dcgm.Init(dcgm.Standalone) }

// retainLibraryForRead keeps the active owner alive until the read finishes.
func (inst *reconnectingInstance) retainLibraryForRead() (func(), error) {
	_, _, release, err := inst.retainReadOwnerGeneration()
	return release, err
}

// ReadEntityValues reads DCGM's cached entity fields without holding a lifecycle
// lock across the native call. Library ownership is acquired inside this layer.
// The library reference outlives session replacement or shutdown if the read blocks.
func ReadEntityValues(inst Instance, group dcgm.Field_Entity_Group, id uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
	if managed, ok := inst.(*reconnectingInstance); ok {
		_, generation, release, err := managed.retainReadOwnerGeneration()
		if err != nil {
			return nil, err
		}
		values, err := dcgm.EntityGetLatestValues(group, id, fields)
		release()
		ReportSessionError(inst, generation, err)
		if err == nil && SessionGeneration(inst) != generation {
			return nil, ErrDCGMUnavailable
		}
		return values, err
	}
	if inst == nil || !inst.DCGMExists() {
		return nil, fmt.Errorf("DCGM is not available")
	}
	finishRead, err := RetainLibraryForRead(inst)
	if err != nil {
		return nil, err
	}
	defer finishRead()
	return dcgm.EntityGetLatestValues(group, id, fields)
}

// ReadEntityGroupEntities discovers native entities through a tracked read
// lease. A delayed discovery result cannot escape its failed session epoch.
func ReadEntityGroupEntities(inst Instance, group dcgm.Field_Entity_Group) ([]uint, error) {
	if managed, ok := inst.(*reconnectingInstance); ok {
		_, generation, release, err := managed.retainReadOwnerGeneration()
		if err != nil {
			return nil, err
		}
		entities, err := dcgm.GetEntityGroupEntities(group)
		release()
		ReportSessionError(inst, generation, err)
		if err == nil && SessionGeneration(inst) != generation {
			return nil, ErrDCGMUnavailable
		}
		return entities, err
	}
	if inst == nil || !inst.DCGMExists() {
		return nil, ErrDCGMUnavailable
	}
	release, err := RetainLibraryForRead(inst)
	if err != nil {
		return nil, err
	}
	defer release()
	return dcgm.GetEntityGroupEntities(group)
}

var newInstanceFunc = newInitializedInstance

// New creates a DCGM instance. It returns a no-op instance when a complete
// DCGM session cannot be initialized.
func New() (Instance, error) {
	nativeInitializationMu.Lock()
	defer nativeInitializationMu.Unlock()
	return newInitializedInstance()
}

// NewWithGroupName creates a DCGM instance with a caller-owned DCGM group name.
// It has the same initialization behavior as New.
func NewWithGroupName(groupName string) (Instance, error) {
	nativeInitializationMu.Lock()
	defer nativeInitializationMu.Unlock()
	return newInitializedInstanceWithGroupName(groupName)
}

// NewWithContext creates a reconnecting DCGM instance with a bounded initial
// wait. If a complete session cannot be initialized, it starts with a no-op
// instance so callers can continue while initialization is retried.
func NewWithContext(ctx context.Context) (Instance, error) {
	return NewWithContextAndGroupName(ctx, defaultDCGMGroupName)
}

type initializationResult struct {
	inst Instance
	err  error
}

func initializeWithContext(ctx context.Context, groupName string) (Instance, error, bool) {
	resultCh := make(chan initializationResult)
	initFn := newInstanceFunc

	go func() {
		nativeInitializationMu.Lock()
		defer nativeInitializationMu.Unlock()
		inst, err := initFnWithGroupName(initFn, groupName)
		select {
		case resultCh <- initializationResult{inst: inst, err: err}:
		case <-ctx.Done():
			// The caller has stopped waiting, so this goroutine owns any
			// instance that finished initialization after the deadline.
			if err == nil && inst != nil {
				_ = inst.Shutdown()
			}
		}
	}()

	select {
	case res := <-resultCh:
		return res.inst, res.err, false
	case <-ctx.Done():
		return nil, nil, true
	}
}

// NewWithContextAndGroupName creates a DCGM instance with a bounded wait and
// caller-owned DCGM group name. If a complete session cannot be initialized,
// it starts with a no-op instance so initialization can be retried.
func NewWithContextAndGroupName(ctx context.Context, groupName string) (Instance, error) {
	inst, err, timedOut := initializeWithContext(ctx, groupName)
	if err != nil {
		return nil, err
	}
	if timedOut {
		log.Logger.Warnw(
			"DCGM initialization timed out; continuing with no-op instance and retrying complete initialization in background",
			"error", ctx.Err(),
			"retryInterval", dcgmReconnectInterval.String(),
		)
		unavailable := &noOpInstance{err: fmt.Errorf("%w: DCGM initialization: %w", ErrDCGMUnavailable, ctx.Err())}
		return newReconnectingInstanceWithGroupName(unavailable, dcgmReconnectInterval, groupName), nil
	}
	if inst == nil || !inst.DCGMExists() {
		log.Logger.Warnw(
			"DCGM session unavailable at startup; continuing with no-op instance and retrying complete initialization in background",
			"retryInterval", dcgmReconnectInterval.String(),
		)
	}
	return newReconnectingInstanceWithGroupName(inst, dcgmReconnectInterval, groupName), nil
}

// NewOnceWithContextAndGroupName creates a bounded, non-reconnecting DCGM
// instance for short-lived operations. If initialization exceeds the context
// deadline, it returns a no-op instance and cleans up any late result.
func NewOnceWithContextAndGroupName(ctx context.Context, groupName string) (Instance, error) {
	inst, err, timedOut := initializeWithContext(ctx, groupName)
	if err != nil {
		return nil, err
	}
	if timedOut {
		log.Logger.Warnw(
			"DCGM initialization timed out; continuing with no-op instance",
			"error", ctx.Err(),
		)
		return NewNoOp(), nil
	}
	if inst == nil {
		return NewNoOp(), nil
	}
	return inst, nil
}

func initFnWithGroupName(initFn func() (Instance, error), groupName string) (Instance, error) {
	if groupName == "" || groupName == defaultDCGMGroupName {
		return initFn()
	}
	return newInitializedInstanceWithGroupName(groupName)
}

var newConnectedInstanceFunc = func() (Instance, error) {
	return newConnectedInstance(defaultDCGMGroupName)
}

var newConnectedInstanceWithGroupNameFunc = func(groupName string) (Instance, error) {
	return newConnectedInstance(groupName)
}

var dcgmInitFunc = func(candidate dcgmendpoint.Candidate) (func(), error) {
	return dcgm.Init(dcgm.Standalone, candidate.Address, candidate.UnixSocketFlag())
}

var dcgmNewDefaultGroupFunc = dcgm.NewDefaultGroup

func newInitializedInstance() (Instance, error) {
	connectedInst, err := newConnectedInstanceFunc()
	if err != nil {
		log.Logger.Warnw("DCGM initialization failed, returning no-op instance", "error", err)
		return &noOpInstance{err: fmt.Errorf("%w: %w", ErrDCGMUnavailable, err)}, nil
	}
	return connectedInst, nil
}

func newInitializedInstanceWithGroupName(groupName string) (Instance, error) {
	if groupName == "" {
		groupName = defaultDCGMGroupName
	}
	connectedInst, err := connectWithGroupName(groupName)
	if err != nil {
		log.Logger.Warnw("DCGM initialization failed, returning no-op instance", "error", err)
		return &noOpInstance{err: fmt.Errorf("%w: %w", ErrDCGMUnavailable, err)}, nil
	}
	return connectedInst, nil
}

func connectWithGroupName(groupName string) (Instance, error) {
	if groupName == "" || groupName == defaultDCGMGroupName {
		return newConnectedInstanceFunc()
	}
	return newConnectedInstanceWithGroupNameFunc(groupName)
}

func newConnectedInstance(groupName string) (Instance, error) {
	if groupName == "" {
		groupName = defaultDCGMGroupName
	}
	candidates := dcgmendpoint.ResolveFromEnv()
	var candidateErrors []error
	for _, candidate := range candidates {
		connectedInst, err := newConnectedInstanceAt(groupName, candidate)
		if err != nil {
			candidateErrors = append(candidateErrors, fmt.Errorf("%s: %w", candidate.Address, err))
			continue
		}
		if len(candidates) > 1 {
			log.Logger.Infow("selected DCGM HostEngine endpoint", "address", candidate.Address)
		}
		return connectedInst, nil
	}
	return nil, fmt.Errorf("failed to connect to any DCGM HostEngine endpoint: %w", errors.Join(candidateErrors...))
}

func newConnectedInstanceAt(groupName string, candidate dcgmendpoint.Candidate) (Instance, error) {
	cleanup, err := dcgmInitFunc(candidate)
	if err != nil {
		return nil, err
	}

	log.Logger.Debugw("DCGM initialized successfully")

	// GPU membership is required session state. If enumeration fails, reject
	// this candidate so the reconnect loop retries complete initialization
	// instead of publishing an apparently connected session with no GPUs.
	deviceIDs, err := enumerateDeviceInventory()
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, err
	}

	devices, inventoryComplete, inventoryErr := queryDeviceInventoryFields(deviceIDs)
	if IsSessionRecoveryRequired(inventoryErr) {
		// The live query proved that this candidate session is unusable. Let the
		// reconnect loop build a fresh session instead of publishing this one.
		if cleanup != nil {
			cleanup()
		}
		return nil, inventoryErr
	}

	// Create group with GPUs. Components add their own entities (e.g., NVSwitch).
	groupHandle, err := dcgmNewDefaultGroupFunc(groupName)
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, fmt.Errorf("failed to create custom DCGM group: %w", err)
	}

	log.Logger.Infow("created custom DCGM group for isolated health monitoring", "groupName", groupName)

	if inventoryErr != nil {
		// Enumeration succeeded, so retain the ID-only devices for presence
		// checks and retry inventory enrichment during field-cache polling.
		log.Logger.Warnw("DCGM device inventory is incomplete; will retry", "error", inventoryErr)
	} else if !inventoryComplete {
		log.Logger.Warnw("DCGM device inventory has retryable field failures; will retry")
	}
	log.Logger.Infow("cached device information", "numDevices", len(devices))

	connectedInst := &instance{
		dcgmExists:  true,
		groupHandle: groupHandle,
		cleanup:     cleanup,
		inventory:   newDeviceInventory(devices, inventoryComplete),
	}

	return connectedInst, nil
}

var _ Instance = &instance{}

// SystemHealthResult stores health check results for a system.
type SystemHealthResult struct {
	Health    dcgm.HealthResult
	Incidents []dcgm.Incident
}

type instance struct {
	dcgmExists   bool
	groupHandle  dcgm.GroupHandle
	cleanup      func()
	shutdownOnce sync.Once

	inventory *deviceInventory

	// Health watch tracking
	watchedSystemsMu sync.Mutex
	watchedSystems   dcgm.HealthSystem

	// Field watch tracking
	watchedFieldsMu sync.Mutex
	watchedFields   []dcgm.Short
}

func (inst *instance) DCGMExists() bool {
	return inst.dcgmExists
}

func (inst *instance) AddEntityToGroup(entityID uint) error {
	if err := dcgm.AddEntityToGroup(inst.groupHandle, dcgm.FE_SWITCH, entityID); err != nil {
		return fmt.Errorf("failed to add entity %d to DCGM group: %w", entityID, err)
	}
	return nil
}

func (inst *instance) GetGroupHandle() dcgm.GroupHandle {
	return inst.groupHandle
}

func (inst *instance) GetDevices() []DeviceInfo {
	return inst.inventory.snapshot()
}

func (inst *instance) enrichDeviceInventoryIfIncomplete() error {
	return inst.inventory.enrichIfIncomplete()
}

func (inst *instance) AddHealthWatch(system dcgm.HealthSystem) error {
	inst.watchedSystemsMu.Lock()
	defer inst.watchedSystemsMu.Unlock()

	newSystems := inst.watchedSystems | system

	if err := dcgm.HealthSet(inst.groupHandle, newSystems); err != nil {
		return fmt.Errorf("failed to set DCGM health watch for system 0x%x: %w", system, err)
	}

	inst.watchedSystems = newSystems
	log.Logger.Debugw("added DCGM health watch", "system", system, "totalSystems", inst.watchedSystems)
	return nil
}

func (inst *instance) RemoveHealthWatch(system dcgm.HealthSystem) error {
	inst.watchedSystemsMu.Lock()
	defer inst.watchedSystemsMu.Unlock()

	newSystems := inst.watchedSystems &^ system

	if err := dcgm.HealthSet(inst.groupHandle, newSystems); err != nil {
		return fmt.Errorf("failed to remove DCGM health watch for system 0x%x: %w", system, err)
	}

	inst.watchedSystems = newSystems
	log.Logger.Debugw("removed DCGM health watch", "system", system, "totalSystems", inst.watchedSystems)
	return nil
}

// HealthCheck performs a health check. Use DCGMHealthCache for efficient polling.
func (inst *instance) HealthCheck(system dcgm.HealthSystem) (dcgm.HealthResult, []dcgm.Incident, error) {
	healthResp, err := dcgm.HealthCheck(inst.groupHandle)
	if err != nil {
		return dcgm.DCGM_HEALTH_RESULT_FAIL, nil, fmt.Errorf("failed to perform DCGM health check: %w", err)
	}

	systemResults := make(map[dcgm.HealthSystem]SystemHealthResult)

	for _, sys := range allHealthSystems {
		systemResults[sys] = SystemHealthResult{
			Health:    dcgm.DCGM_HEALTH_RESULT_PASS,
			Incidents: nil,
		}
	}

	for _, incident := range healthResp.Incidents {
		result := systemResults[incident.System]
		result.Incidents = append(result.Incidents, incident)

		if incident.Health == dcgm.DCGM_HEALTH_RESULT_FAIL {
			result.Health = dcgm.DCGM_HEALTH_RESULT_FAIL
		} else if incident.Health == dcgm.DCGM_HEALTH_RESULT_WARN && result.Health != dcgm.DCGM_HEALTH_RESULT_FAIL {
			result.Health = dcgm.DCGM_HEALTH_RESULT_WARN
		}

		systemResults[incident.System] = result
	}

	result, exists := systemResults[system]
	if exists {
		return result.Health, result.Incidents, nil
	}
	return dcgm.DCGM_HEALTH_RESULT_PASS, nil, nil
}

// AddFieldsToWatch registers fields to be watched (tracking only).
// Field watching is set up by FieldValueCache when it's created.
func (inst *instance) AddFieldsToWatch(fields []dcgm.Short) error {
	inst.watchedFieldsMu.Lock()
	defer inst.watchedFieldsMu.Unlock()

	// Add fields, avoiding duplicates
	for _, field := range fields {
		found := false
		for _, existing := range inst.watchedFields {
			if existing == field {
				found = true
				break
			}
		}
		if !found {
			inst.watchedFields = append(inst.watchedFields, field)
		}
	}

	log.Logger.Debugw("registered fields with DCGM instance",
		"numFieldsAdded", len(fields),
		"totalFields", len(inst.watchedFields))

	return nil
}

// GetWatchedFields returns a copy of all registered fields.
// This is used by FieldValueCache to set up watching.
func (inst *instance) GetWatchedFields() []dcgm.Short {
	inst.watchedFieldsMu.Lock()
	defer inst.watchedFieldsMu.Unlock()

	// Return a defensive copy
	fieldsCopy := make([]dcgm.Short, len(inst.watchedFields))
	copy(fieldsCopy, inst.watchedFields)
	return fieldsCopy
}

// RemoveFieldsFromWatch unregisters fields from watching.
func (inst *instance) RemoveFieldsFromWatch(fields []dcgm.Short) error {
	inst.watchedFieldsMu.Lock()
	defer inst.watchedFieldsMu.Unlock()

	// Build a set of fields to remove for O(1) lookup
	toRemove := make(map[dcgm.Short]bool, len(fields))
	for _, field := range fields {
		toRemove[field] = true
	}

	// Build a new slice without the fields to remove
	newWatched := inst.watchedFields[:0]
	for _, field := range inst.watchedFields {
		if !toRemove[field] {
			newWatched = append(newWatched, field)
		}
	}
	inst.watchedFields = newWatched

	log.Logger.Debugw("unregistered fields from DCGM instance",
		"numFieldsRemoved", len(fields),
		"totalFields", len(inst.watchedFields))

	return nil
}

// GetLatestValuesForFields queries DCGM for the latest field values.
// Note: Prefer using FieldValueCache instead of calling this directly for better performance.
func (inst *instance) GetLatestValuesForFields(deviceID uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
	return dcgm.GetLatestValuesForFields(deviceID, fields)
}

// Shutdown releases the native owner once. Outstanding read references keep
// the library loaded until their callers finish.
func (inst *instance) Shutdown() error {
	inst.shutdownOnce.Do(func() {
		if err := dcgm.DestroyGroup(inst.groupHandle); err != nil {
			log.Logger.Warnw("failed to destroy custom DCGM group", "error", err)
		}
		if inst.cleanup != nil {
			inst.cleanup()
		}
	})
	return nil
}

var _ Instance = &reconnectingInstance{}

// reconnectingInstance owns one native connection generation at a time.
// Logical invalidation never waits for native RPCs; retirement and fresh
// initialization run in the recovery worker after active reads finish.
type reconnectingInstance struct {
	// Keep watch registrations stable while we replay them on a new connection.
	stateMu sync.RWMutex
	// Let setup finish before we forget the native handles it created.
	sessionMu sync.RWMutex
	// Protect connection state, and release this lock before native calls.
	lifecycleMu sync.Mutex

	current        Instance
	retired        Instance
	lastDevices    []DeviceInfo
	nativeReads    sync.WaitGroup
	outageErr      error
	watchedSystems dcgm.HealthSystem
	watchedFields  map[dcgm.Short]struct{}
	groupEntities  map[uint]struct{}
	callbacks      []func()
	shuttingDown   bool
	generation     uint64

	reconnectInterval time.Duration
	groupName         string
	stopCh            chan struct{}
	wakeCh            chan struct{}
	workerDone        chan struct{}
	shutdownOnce      sync.Once
}

type reconnectStateSnapshot struct {
	groupEntities  []uint
	watchedSystems dcgm.HealthSystem
	watchedFields  []dcgm.Short
}

// SessionGeneration identifies the native owner associated with an operation.
// Capture it under AcquireSession for native calls made outside this package.
func SessionGeneration(inst Instance) uint64 {
	if provider, ok := inst.(interface{ SessionGeneration() uint64 }); ok {
		return provider.SessionGeneration()
	}
	return 0
}

// ReportSessionError schedules recovery for the generation that failed. It can
// safely be called while holding AcquireSession or collector setup locks.
func ReportSessionError(inst Instance, generation uint64, err error) {
	if reporter, ok := inst.(interface{ reportSessionError(uint64, error) }); ok {
		reporter.reportSessionError(generation, err)
	}
}

// SessionGeneration returns the current logical generation, including changes
// caused by invalidation and terminal shutdown.
func (inst *reconnectingInstance) SessionGeneration() uint64 {
	inst.lifecycleMu.Lock()
	defer inst.lifecycleMu.Unlock()
	return inst.generation
}

// ConnectionError returns a stable diagnostic for the current outage. Retry
// attempts are logged separately so they do not churn backend alert metadata.
func (inst *reconnectingInstance) ConnectionError() error {
	inst.lifecycleMu.Lock()
	defer inst.lifecycleMu.Unlock()
	if inst.outageErr != nil {
		return inst.outageErr
	}
	if inst.shuttingDown || inst.current == nil || !inst.current.DCGMExists() {
		return ErrDCGMUnavailable
	}
	return nil
}

// detachCurrentLocked prevents new operations from retaining the failed owner.
// The caller holds lifecycleMu; the recovery worker performs native cleanup.
func (inst *reconnectingInstance) detachCurrentLocked() {
	if inst.current != nil {
		inst.lastDevices = inst.current.GetDevices()
		inst.retired = inst.current
		inst.current = nil
	}
}

// reportSessionError changes logical state using only short Go locks. Delayed
// failures from an old generation cannot invalidate a replacement session.
func (inst *reconnectingInstance) reportSessionError(generation uint64, err error) {
	if !IsSessionRecoveryRequired(err) {
		return
	}
	inst.lifecycleMu.Lock()
	if inst.shuttingDown || generation != inst.generation || inst.outageErr != nil {
		inst.lifecycleMu.Unlock()
		return
	}
	inst.outageErr = fmt.Errorf("%w: %w", ErrDCGMUnavailable, err)
	inst.generation++
	inst.detachCurrentLocked()
	inst.lifecycleMu.Unlock()
	log.Logger.Warnw("DCGM session unavailable; reconnecting in background", "error", err)
	inst.wake()
}

// wake coalesces simultaneous failures into at most one pending worker signal.
func (inst *reconnectingInstance) wake() {
	select {
	case inst.wakeCh <- struct{}{}:
	default:
	}
}

func newReconnectingInstance(initial Instance, reconnectInterval time.Duration) Instance {
	return newReconnectingInstanceWithGroupName(initial, reconnectInterval, defaultDCGMGroupName)
}

func newReconnectingInstanceWithGroupName(initial Instance, reconnectInterval time.Duration, groupName string) Instance {
	if initial == nil {
		initial = NewNoOp()
	}
	if reconnectInterval <= 0 {
		reconnectInterval = defaultDCGMReconnectInterval
	}
	if groupName == "" {
		groupName = defaultDCGMGroupName
	}
	inst := &reconnectingInstance{
		current:           initial,
		watchedFields:     make(map[dcgm.Short]struct{}),
		groupEntities:     make(map[uint]struct{}),
		reconnectInterval: reconnectInterval,
		groupName:         groupName,
		stopCh:            make(chan struct{}),
		wakeCh:            make(chan struct{}, 1),
		workerDone:        make(chan struct{}),
		generation:        1,
	}
	if !initial.DCGMExists() {
		inst.outageErr = ConnectionError(initial)
	}
	for _, field := range initial.GetWatchedFields() {
		inst.watchedFields[field] = struct{}{}
	}
	go inst.reconnectLoop()
	return inst
}

// reconnectLoop is the sole automatic retry worker. A stuck native call can
// delay this worker, but cannot create overlapping native ownership or retries.
func (inst *reconnectingInstance) reconnectLoop() {
	// Signal completion only after the worker's final native retirement.
	defer func() {
		inst.retireCurrent()
		close(inst.workerDone)
	}()
	var nextAllowed time.Time
	for {
		if inst.DCGMExists() {
			select {
			case <-inst.stopCh:
				return
			case <-inst.wakeCh:
			}
			continue
		}
		err := inst.reconnectNow(nextAllowed)
		if errors.Is(err, errReconnectAborted) {
			return
		}
		// Every completed attempt, including success, starts a new cooldown.
		nextAllowed = time.Now().Add(inst.reconnectInterval)
		if err != nil {
			log.Logger.Infow("DCGM reconnect attempt failed, will retry", "error", err, "retryInterval", inst.reconnectInterval.String())
		}
	}
}

// retireCurrent runs only in the recovery worker, with new reads already blocked.
// It resets local handles, waits for active calls, then releases the native owner.
func (inst *reconnectingInstance) retireCurrent() {
	warning := time.AfterFunc(nativeDrainWarningAfter, func() {
		log.Logger.Warnw("DCGM native retirement timed out; waiting for active operations before reconnecting", "wait", nativeDrainWarningAfter.String())
	})
	defer warning.Stop()
	inst.sessionMu.Lock()
	inst.lifecycleMu.Lock()
	old := inst.retired
	inst.retired = nil
	inst.lifecycleMu.Unlock()
	if old != nil && old.DCGMExists() {
		inst.runReconnectCallbacks()
	}
	inst.sessionMu.Unlock()

	// New reads are already blocked. The worker publishes the next owner only
	// after Wait returns, so no new Add can race with this wait.
	inst.nativeReads.Wait()
	if old != nil {
		_ = old.Shutdown()
	}
}

func (inst *reconnectingInstance) enrichDeviceInventoryIfIncomplete() error {
	owner, generation, release, err := inst.retainReadOwnerGeneration()
	if owner == nil {
		return nil
	}
	if err != nil {
		return err
	}
	if enricher, ok := owner.(deviceInventoryEnricher); ok {
		err = enricher.enrichDeviceInventoryIfIncomplete()
	}
	release()
	ReportSessionError(inst, generation, err)
	if err == nil && SessionGeneration(inst) != generation {
		return ErrDCGMUnavailable
	}
	return err
}

// reconnectNow retires the unavailable owner before waiting to initialize a
// fresh connection. A failed replay never publishes a partial session.
// Only the recovery worker calls this, so two attempts cannot run at once.
func (inst *reconnectingInstance) reconnectNow(nextAllowed time.Time) error {
	inst.lifecycleMu.Lock()
	if inst.shuttingDown {
		inst.lifecycleMu.Unlock()
		return errReconnectAborted
	}
	// Retire initial no-op owners too; they own no native reference.
	inst.detachCurrentLocked()
	expectedGeneration := inst.generation
	inst.lifecycleMu.Unlock()
	inst.retireCurrent()

	// Retirement stays prompt. Cooldown holds no locks, and wake notifications
	// cannot shorten it; shutdown can still interrupt the wait.
	if delay := time.Until(nextAllowed); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-inst.stopCh:
			return errReconnectAborted
		case <-timer.C:
		}
	}

	// This lock also waits for a timed-out initial C call and its late cleanup.
	nativeInitializationMu.Lock()
	inst.lifecycleMu.Lock()
	aborted := inst.shuttingDown || inst.generation != expectedGeneration
	inst.lifecycleMu.Unlock()
	if aborted {
		nativeInitializationMu.Unlock()
		return errReconnectAborted
	}
	connectedInst, err := connectWithGroupName(inst.groupName)
	nativeInitializationMu.Unlock()
	if err != nil {
		inst.lifecycleMu.Lock()
		if inst.outageErr == nil {
			inst.outageErr = fmt.Errorf("%w: %w", ErrDCGMUnavailable, err)
		}
		inst.lifecycleMu.Unlock()
		return err
	}
	if connectedInst == nil || !connectedInst.DCGMExists() {
		if connectedInst != nil {
			_ = connectedInst.Shutdown()
		}
		return ErrDCGMUnavailable
	}

	inst.sessionMu.Lock()
	defer inst.sessionMu.Unlock()
	inst.lifecycleMu.Lock()
	if inst.shuttingDown || inst.generation != expectedGeneration {
		inst.lifecycleMu.Unlock()
		_ = connectedInst.Shutdown()
		return errReconnectAborted
	}
	inst.lifecycleMu.Unlock()
	inst.stateMu.Lock()
	if err := inst.replayState(connectedInst, inst.snapshotStateLocked()); err != nil {
		inst.stateMu.Unlock()
		_ = connectedInst.Shutdown()
		return err
	}
	// Keep admission unavailable until all old outputs are reset. stateMu
	// stays held so registrations cannot slip between replay and publication.
	// Reset callbacks use only local collector state; they may read connection
	// status but must not modify the desired registrations.
	for _, callback := range inst.callbacks {
		callback()
	}
	inst.lifecycleMu.Lock()
	if inst.shuttingDown || inst.generation != expectedGeneration {
		inst.lifecycleMu.Unlock()
		inst.stateMu.Unlock()
		_ = connectedInst.Shutdown()
		return errReconnectAborted
	}
	inst.current = connectedInst
	inst.lastDevices = connectedInst.GetDevices()
	inst.outageErr = nil
	inst.generation++
	inst.lifecycleMu.Unlock()
	inst.stateMu.Unlock()
	log.Logger.Infow("DCGM reconnected successfully")
	return nil
}

func (inst *reconnectingInstance) snapshotStateLocked() reconnectStateSnapshot {
	groupEntities := make([]uint, 0, len(inst.groupEntities))
	for id := range inst.groupEntities {
		groupEntities = append(groupEntities, id)
	}
	slices.Sort(groupEntities)
	fields := make([]dcgm.Short, 0, len(inst.watchedFields))
	for field := range inst.watchedFields {
		fields = append(fields, field)
	}
	slices.Sort(fields)
	return reconnectStateSnapshot{groupEntities: groupEntities, watchedSystems: inst.watchedSystems, watchedFields: fields}
}

func (inst *reconnectingInstance) replayState(connectedInst Instance, snapshot reconnectStateSnapshot) error {
	for _, entityID := range snapshot.groupEntities {
		if err := connectedInst.AddEntityToGroup(entityID); err != nil {
			return fmt.Errorf("replay DCGM entity %d: %w", entityID, err)
		}
	}
	if snapshot.watchedSystems != 0 {
		if err := connectedInst.AddHealthWatch(snapshot.watchedSystems); err != nil {
			return fmt.Errorf("replay DCGM health watches: %w", err)
		}
	}
	if len(snapshot.watchedFields) != 0 {
		if err := connectedInst.AddFieldsToWatch(snapshot.watchedFields); err != nil {
			return fmt.Errorf("replay DCGM fields: %w", err)
		}
	}
	return nil
}

// RegisterReconnectCallback registers a native-handle/cache reset. The callback
// runs at invalidation and successful reconnect, under the session write gate.
// It must not acquire the session gate or modify desired registrations.
func (inst *reconnectingInstance) RegisterReconnectCallback(callback func()) {
	if callback == nil {
		return
	}
	inst.stateMu.Lock()
	inst.callbacks = append(inst.callbacks, callback)
	inst.stateMu.Unlock()
}

// AcquireSession pins setup and publication, not cached native reads. Callbacks
// run under the write gate and must not acquire it recursively.
func (inst *reconnectingInstance) AcquireSession() func() {
	inst.sessionMu.RLock()
	return inst.sessionMu.RUnlock
}

func (inst *reconnectingInstance) runReconnectCallbacks() {
	inst.stateMu.RLock()
	callbacks := slices.Clone(inst.callbacks)
	inst.stateMu.RUnlock()
	for _, callback := range callbacks {
		callback()
	}
}

func (inst *reconnectingInstance) DCGMExists() bool { return inst.ConnectionError() == nil }

// callRegisteredOwner applies a desired-state update to a usable native owner.
// When unavailable, the state is already retained for the next replay.
func (inst *reconnectingInstance) callRegisteredOwner(call func(Instance) error) error {
	owner, generation, release, err := inst.retainReadOwnerGeneration()
	if owner == nil {
		return nil
	}
	if err != nil {
		return err
	}
	err = call(owner)
	release()
	ReportSessionError(inst, generation, err)
	return err
}

func (inst *reconnectingInstance) AddEntityToGroup(entityID uint) error {
	inst.stateMu.Lock()
	inst.groupEntities[entityID] = struct{}{}
	inst.stateMu.Unlock()
	return inst.callRegisteredOwner(func(owner Instance) error { return owner.AddEntityToGroup(entityID) })
}

func (inst *reconnectingInstance) AddHealthWatch(system dcgm.HealthSystem) error {
	inst.stateMu.Lock()
	inst.watchedSystems |= system
	inst.stateMu.Unlock()
	return inst.callRegisteredOwner(func(owner Instance) error { return owner.AddHealthWatch(system) })
}

func (inst *reconnectingInstance) RemoveHealthWatch(system dcgm.HealthSystem) error {
	inst.stateMu.Lock()
	inst.watchedSystems &^= system
	inst.stateMu.Unlock()
	return inst.callRegisteredOwner(func(owner Instance) error { return owner.RemoveHealthWatch(system) })
}

func (inst *reconnectingInstance) HealthCheck(system dcgm.HealthSystem) (dcgm.HealthResult, []dcgm.Incident, error) {
	owner, generation, release, err := inst.retainReadOwnerGeneration()
	if err != nil {
		return dcgm.DCGM_HEALTH_RESULT_FAIL, nil, err
	}
	result, incidents, err := owner.HealthCheck(system)
	release()
	ReportSessionError(inst, generation, err)
	if err == nil && inst.SessionGeneration() != generation {
		return dcgm.DCGM_HEALTH_RESULT_FAIL, nil, ErrDCGMUnavailable
	}
	return result, incidents, err
}

func (inst *reconnectingInstance) AddFieldsToWatch(fields []dcgm.Short) error {
	inst.stateMu.Lock()
	for _, field := range fields {
		inst.watchedFields[field] = struct{}{}
	}
	inst.stateMu.Unlock()
	return inst.callRegisteredOwner(func(owner Instance) error { return owner.AddFieldsToWatch(fields) })
}

func (inst *reconnectingInstance) GetWatchedFields() []dcgm.Short {
	inst.stateMu.RLock()
	defer inst.stateMu.RUnlock()
	fields := make([]dcgm.Short, 0, len(inst.watchedFields))
	for field := range inst.watchedFields {
		fields = append(fields, field)
	}
	slices.Sort(fields)
	return fields
}

func (inst *reconnectingInstance) RemoveFieldsFromWatch(fields []dcgm.Short) error {
	inst.stateMu.Lock()
	for _, field := range fields {
		delete(inst.watchedFields, field)
	}
	inst.stateMu.Unlock()
	return inst.callRegisteredOwner(func(owner Instance) error { return owner.RemoveFieldsFromWatch(fields) })
}

// retainReadOwnerGeneration tracks a read before invalidation can detach its owner.
// Retirement waits for the read to finish, so the owner's library stays loaded.
func (inst *reconnectingInstance) retainReadOwnerGeneration() (Instance, uint64, func(), error) {
	inst.lifecycleMu.Lock()
	defer inst.lifecycleMu.Unlock()
	if inst.shuttingDown || inst.outageErr != nil || inst.current == nil || !inst.current.DCGMExists() {
		err := inst.outageErr
		if err == nil {
			err = ErrDCGMUnavailable
		}
		return nil, inst.generation, nil, err
	}
	// Recording the read under lifecycleMu keeps it ahead of invalidation.
	inst.nativeReads.Add(1)
	return inst.current, inst.generation, sync.OnceFunc(inst.nativeReads.Done), nil
}

func (inst *reconnectingInstance) GetLatestValuesForFields(deviceID uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
	owner, generation, release, err := inst.retainReadOwnerGeneration()
	if err != nil {
		return nil, err
	}
	values, err := owner.GetLatestValuesForFields(deviceID, fields)
	release()
	ReportSessionError(inst, generation, err)
	if err == nil && inst.SessionGeneration() != generation {
		return nil, ErrDCGMUnavailable
	}
	return values, err
}

func (inst *reconnectingInstance) GetGroupHandle() dcgm.GroupHandle {
	inst.lifecycleMu.Lock()
	defer inst.lifecycleMu.Unlock()
	if inst.current == nil {
		return dcgm.GroupHandle{}
	}
	return inst.current.GetGroupHandle()
}

func (inst *reconnectingInstance) GetDevices() []DeviceInfo {
	inst.lifecycleMu.Lock()
	defer inst.lifecycleMu.Unlock()
	if inst.current == nil {
		return slices.Clone(inst.lastDevices)
	}
	return inst.current.GetDevices()
}

// Shutdown immediately rejects new operations, then waits for worker-owned
// cleanup or a bounded timeout. It never forces teardown of active native calls.
func (inst *reconnectingInstance) Shutdown() error {
	inst.shutdownOnce.Do(func() {
		inst.lifecycleMu.Lock()
		inst.shuttingDown = true
		inst.generation++
		inst.outageErr = ErrDCGMUnavailable
		inst.detachCurrentLocked()
		if inst.stopCh != nil {
			close(inst.stopCh)
		}
		inst.lifecycleMu.Unlock()
	})
	select {
	case <-inst.workerDone:
		return nil
	default:
	}
	timer := time.NewTimer(dcgmShutdownTimeout)
	defer timer.Stop()
	select {
	case <-inst.workerDone:
		return nil
	case <-timer.C:
		return fmt.Errorf("DCGM recovery worker cleanup timed out: %w", context.DeadlineExceeded)
	}
}

var _ Instance = &noOpInstance{}

// NewNoOp creates a no-op DCGM instance.
func NewNoOp() Instance {
	return &noOpInstance{}
}

type noOpInstance struct{ err error }

// ConnectionError preserves startup diagnostics for an unavailable instance.
func (inst *noOpInstance) ConnectionError() error {
	if inst.err != nil {
		return inst.err
	}
	return ErrDCGMUnavailable
}

func (inst *noOpInstance) DCGMExists() bool                     { return false }
func (inst *noOpInstance) AddEntityToGroup(entityID uint) error { return nil }
func (inst *noOpInstance) GetGroupHandle() dcgm.GroupHandle {
	return dcgm.GroupHandle{}
}
func (inst *noOpInstance) GetDevices() []DeviceInfo { return nil }
func (inst *noOpInstance) AddHealthWatch(system dcgm.HealthSystem) error {
	return nil
}
func (inst *noOpInstance) RemoveHealthWatch(system dcgm.HealthSystem) error {
	return nil
}
func (inst *noOpInstance) HealthCheck(system dcgm.HealthSystem) (dcgm.HealthResult, []dcgm.Incident, error) {
	return dcgm.DCGM_HEALTH_RESULT_PASS, nil, nil
}
func (inst *noOpInstance) AddFieldsToWatch(fields []dcgm.Short) error {
	return nil
}
func (inst *noOpInstance) GetWatchedFields() []dcgm.Short {
	return nil
}
func (inst *noOpInstance) RemoveFieldsFromWatch(fields []dcgm.Short) error {
	return nil
}
func (inst *noOpInstance) GetLatestValuesForFields(deviceID uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
	return nil, fmt.Errorf("DCGM is not available")
}
func (inst *noOpInstance) Shutdown() error { return nil }
