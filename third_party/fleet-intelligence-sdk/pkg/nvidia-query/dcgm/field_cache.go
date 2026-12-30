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
	"fmt"
	"sync"
	"time"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
)

// FieldValueCache manages centralized DCGM field watching and caching.
// Polls field values in the background and provides cached results to components.
type FieldValueCache struct {
	ctx      context.Context
	cancel   context.CancelFunc
	instance Instance

	mu         sync.RWMutex
	values     map[uint]map[dcgm.Short]dcgm.FieldValue_v1 // deviceID -> fieldID -> value
	lastUpdate time.Time
	// lastError records setup or non-transient cached-read errors. A poll with
	// no non-transient read error clears it, even if devices were skipped.
	lastError error

	// fieldWatches owns the DCGM sampling groups for registered fields.
	// It is initialized after enabled components register their fields.
	fieldWatches *FieldWatches
	// watchIntervals retains settings until deferred field-watch construction.
	watchIntervals CollectionIntervals
	fieldGroupName string
	pollInterval   time.Duration
	startOnce      sync.Once
	// pollMu orders polls without making Stop or reconnect wait for cached reads.
	pollMu sync.Mutex
	// registrationMu protects watch resources and publication across reconnects.
	registrationMu sync.Mutex
	// resetGeneration increments whenever the cache is reset. Poll discards a
	// read batch if this counter changed while the read was in progress.
	resetGeneration uint64
}

// NewFieldValueCache creates a cache with the default profile settings.
// pollInterval sets both the standard sampling interval and the cached-read cycle.
// Register component fields before calling SetupFieldWatching or Start.
func NewFieldValueCache(ctx context.Context, instance Instance, pollInterval time.Duration) *FieldValueCache {
	return NewFieldValueCacheWithIntervals(ctx, instance, pollInterval, CollectionIntervals{})
}

// NewFieldValueCacheWithIntervals configures native sampling watches for registered fields.
// pollInterval sets the standard sampling interval and the cached-read cycle.
// watchIntervals supplies the extended interval and field-to-profile overrides.
// Construction allocates no native groups. Register fields before setup or Start.
func NewFieldValueCacheWithIntervals(ctx context.Context, instance Instance, pollInterval time.Duration, watchIntervals CollectionIntervals) *FieldValueCache {
	cctx, ccancel := context.WithCancel(ctx)
	if pollInterval <= 0 {
		pollInterval = 30 * time.Second
	}

	fc := &FieldValueCache{
		ctx:            cctx,
		watchIntervals: watchIntervals,
		cancel:         ccancel,
		instance:       instance,
		values:         make(map[uint]map[dcgm.Short]dcgm.FieldValue_v1),
		fieldGroupName: "fleetint-default-gpu-fields",
		pollInterval:   pollInterval,
	}

	if registrar, ok := instance.(reconnectCallbackRegistrar); ok {
		registrar.RegisterReconnectCallback(fc.resetAfterReconnect)
	}

	return fc
}

// SetupFieldWatching creates sampling groups for the registered fields and starts
// their native watches. Repeated calls reuse watches that are already ready.
// For tests, use SetupFieldWatchingWithName to provide a unique name.
func (fc *FieldValueCache) SetupFieldWatching() error {
	return fc.SetupFieldWatchingWithName(fc.fieldGroupName)
}

// SetupFieldWatchingWithName uses a custom base name for the sampling groups.
// Each group gets a numeric suffix. Tests can use unique names to avoid conflicts.
func (fc *FieldValueCache) SetupFieldWatchingWithName(fieldGroupName string) error {
	release := AcquireSession(fc.instance)
	defer release()
	fc.registrationMu.Lock()
	defer fc.registrationMu.Unlock()

	fc.mu.Lock()
	fc.fieldGroupName = fieldGroupName
	fc.mu.Unlock()

	return fc.setupLocked()
}

// setupLocked creates missing watches or retries incomplete setup. The caller
// must hold registrationMu. Unavailable DCGM is skipped until a later attempt.
func (fc *FieldValueCache) setupLocked() error {
	if fc.ctx.Err() != nil {
		return context.Canceled
	}

	if fc.instance == nil || !fc.instance.DCGMExists() {
		log.Logger.Debugw("DCGM not available, skipping field watching setup")
		return nil
	}

	// Build sampling groups once from the registered fields. Reuse their field
	// selection and intervals when native watches are recreated.
	if fc.fieldWatches == nil {
		watchedFields := fc.instance.GetWatchedFields()
		if len(watchedFields) == 0 {
			log.Logger.Debugw("no fields registered, skipping field watching setup")
			return nil
		}
		fc.fieldWatches = NewFieldWatches(watchedFields, fc.pollInterval, fc.watchIntervals)
	}

	fc.mu.RLock()
	fieldGroupName := fc.fieldGroupName
	fc.mu.RUnlock()

	if err := fc.fieldWatches.Setup(fieldGroupName, fc.instance.GetGroupHandle()); err != nil {
		fc.mu.Lock()
		fc.lastError = err
		fc.mu.Unlock()
		return err
	}

	return nil
}

// Start performs an initial poll and starts one background polling loop.
// Register component fields first. Poll handles watch setup and retries failures;
// an initial poll failure is logged and does not prevent background retries.
func (fc *FieldValueCache) Start() error {
	var startErr error
	fc.startOnce.Do(func() {
		if err := fc.Poll(); err != nil {
			log.Logger.Warnw("initial poll failed", "error", err)
		}

		go fc.pollLoop()

		log.Logger.Infow("field cache polling started", "interval", fc.pollInterval)
	})

	return startErr
}

// Stop cancels polling and releases field groups without waiting for cached reads.
// An in-flight read batch is discarded after cancellation.
// Failed cleanup is logged and can be retried by calling Stop again.
func (fc *FieldValueCache) Stop() {
	fc.cancel()

	release := AcquireSession(fc.instance)
	defer release()
	fc.registrationMu.Lock()
	defer fc.registrationMu.Unlock()
	if fc.fieldWatches != nil {
		_ = fc.fieldWatches.Close()
	}
}

// resetAfterReconnect discards handles and cached results from the old session.
// The next Poll recreates watches using the retained field selection and intervals.
func (fc *FieldValueCache) resetAfterReconnect() {
	fc.registrationMu.Lock()
	fc.resetGeneration++
	if fc.fieldWatches != nil {
		fc.fieldWatches.Reset()
	}
	defer fc.registrationMu.Unlock()

	fc.mu.Lock()
	fc.values = make(map[uint]map[dcgm.Short]dcgm.FieldValue_v1)
	fc.lastError = nil
	fc.lastUpdate = time.Time{}
	fc.mu.Unlock()
}

// pollLoop reads cached values at the standard interval until cancellation.
// DCGM's native watches control how often the underlying samples change.
func (fc *FieldValueCache) pollLoop() {
	ticker := time.NewTicker(fc.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-fc.ctx.Done():
			return
		case <-ticker.C:
			if err := fc.Poll(); err != nil {
				log.Logger.Warnw("field polling failed", "error", err)
			}
		}
	}
}

// Poll reads all selected fields from DCGM's cache. Used by background polling and scan mode.
// Reads do not force native sampling. Extended samples can therefore repeat across
// polls, with their original DCGM timestamps. Results are published as one batch.
// Transient read errors are skipped. A poll without a non-transient read error
// clears the previous collection error, including when no devices return values.
func (fc *FieldValueCache) Poll() error {
	fc.pollMu.Lock()
	defer fc.pollMu.Unlock()
	if fc.ctx.Err() != nil {
		return context.Canceled
	}
	if fc.instance == nil {
		return fmt.Errorf("DCGM instance is nil")
	}

	if !fc.instance.DCGMExists() {
		// DCGM may become available after startup; keep polling until it is ready.
		log.Logger.Debugw("DCGM not available yet, skipping field poll")
		return nil
	}

	// Inventory identity fields are queried live only until the fixed device
	// membership has a complete snapshot. Sharing this cadence avoids a second
	// background ticker and keeps reconnect responsible only for session setup.
	if enricher, ok := fc.instance.(deviceInventoryEnricher); ok {
		generation := SessionGeneration(fc.instance)
		if err := enricher.enrichDeviceInventoryIfIncomplete(); err != nil {
			ReportSessionError(fc.instance, generation, err)
			log.Logger.Warnw("DCGM device inventory enrichment retry failed", "error", err)
		}
	}

	inputs, err := fc.preparePoll()
	if err != nil {
		ReportSessionError(fc.instance, inputs.sessionGeneration, err)
		return err
	}
	watchedFields, devices := inputs.fields, inputs.devices
	if len(watchedFields) == 0 {
		return nil
	}

	newValues := make(map[uint][]dcgm.FieldValue_v1, len(devices))
	var pollErr error

	for _, device := range devices {
		if err := fc.ctx.Err(); err != nil {
			return err
		}
		fieldValues, err := fc.instance.GetLatestValuesForFields(device.ID, watchedFields)
		if err != nil {
			if IsSessionRecoveryRequired(err) {
				pollErr = fmt.Errorf("device %d: %w", device.ID, err)
				break
			}

			// Check if this is a transient error (benign, don't store)
			if IsTransientError(err) {
				log.Logger.Infow("DCGM transient error, will retry",
					"component", "field_cache",
					"deviceID", device.ID,
					"error", err)
				continue // Skip this device, try next
			}

			// Store error with priority: unhealthy > unknown
			// Wrap error with device context for better debugging
			if pollErr == nil {
				// No error stored yet, store this one
				pollErr = fmt.Errorf("device %d: %w", device.ID, err)
			} else if IsUnhealthyAPIError(err) && !IsUnhealthyAPIError(pollErr) {
				// Replace unknown error with unhealthy error (higher priority)
				pollErr = fmt.Errorf("device %d: %w", device.ID, err)
			}

			// Continue polling other devices regardless of error type
			continue
		}

		newValues[device.ID] = fieldValues
	}

	// Reads use no native field-group handles. Only setup and publication need
	// the lifecycle locks; reset and Stop can proceed while a cached RPC blocks.
	release := AcquireSession(fc.instance)
	defer release()
	fc.registrationMu.Lock()
	defer fc.registrationMu.Unlock()
	if err := fc.ctx.Err(); err != nil {
		return err
	}
	if inputs.resetGeneration != fc.resetGeneration || inputs.sessionGeneration != SessionGeneration(fc.instance) {
		return nil
	}
	if pollErr != nil {
		ReportSessionError(fc.instance, inputs.sessionGeneration, pollErr)
	}
	if err := ConnectionError(fc.instance); err != nil {
		return err
	}
	fc.mu.Lock()
	// Publish the full batch under one lock. Replace old samples even when a
	// read fails, so unavailable values cannot appear as current samples.
	for _, device := range devices {
		deviceValues := fc.values[device.ID]
		clear(deviceValues)
		if deviceValues == nil && len(newValues[device.ID]) > 0 {
			deviceValues = make(map[dcgm.Short]dcgm.FieldValue_v1, len(newValues[device.ID]))
			fc.values[device.ID] = deviceValues
		}
		for _, fieldValue := range newValues[device.ID] {
			deviceValues[fieldValue.FieldID] = fieldValue
		}
	}
	fc.lastUpdate = time.Now()
	fc.lastError = pollErr
	fc.mu.Unlock()

	log.Logger.Debugw("field values cached", "devices", len(devices), "fields", len(watchedFields))
	if pollErr != nil {
		return fmt.Errorf("DCGM error during field polling: %w", pollErr)
	}
	return nil
}

// preparePoll pins the session while setting up watches and capturing immutable
// read inputs. Its locks are released before the first cached-value RPC.
func (fc *FieldValueCache) preparePoll() (fieldReadInputs, error) {
	release := AcquireSession(fc.instance)
	defer release()
	fc.registrationMu.Lock()
	defer fc.registrationMu.Unlock()
	inputs := fieldReadInputs{
		resetGeneration:   fc.resetGeneration,
		sessionGeneration: SessionGeneration(fc.instance),
	}
	if err := ConnectionError(fc.instance); err != nil {
		return inputs, err
	}
	if err := fc.setupLocked(); err != nil {
		return inputs, err
	}
	if fc.fieldWatches == nil {
		return inputs, nil
	}
	inputs.fields = fc.fieldWatches.Fields()
	inputs.devices = fc.instance.GetDevices()
	return inputs, nil
}

// fieldReadInputs binds a cached-read batch to its setup and native session owners.
type fieldReadInputs struct {
	fields            []dcgm.Short
	devices           []DeviceInfo
	resetGeneration   uint64
	sessionGeneration uint64
}

// DeviceFieldValues represents field values for a single device with metadata.
type DeviceFieldValues struct {
	DeviceID uint
	UUID     string
	Values   []dcgm.FieldValue_v1
}

// GetResult returns field values for all devices. Primary API for components.
func (fc *FieldValueCache) GetResult(fields []dcgm.Short) ([]DeviceFieldValues, error) {
	return fc.getResult(fields, false)
}

// GetResultPreservingFieldErrors returns requested fields even when DCGM set a
// non-success field status. GetResult normally removes sentinel payloads, and
// failed fields commonly use those sentinels. Persistence-mode compatibility
// needs the status to distinguish GPU-lost/reset-required from an unsupported
// field, so it opts into retaining these entries.
//
// A failed field's payload may be a sentinel and must not be decoded. Callers
// must check FieldValue_v1.Status before reading its value.
func (fc *FieldValueCache) GetResultPreservingFieldErrors(fields []dcgm.Short) ([]DeviceFieldValues, error) {
	return fc.getResult(fields, true)
}

func (fc *FieldValueCache) getResult(fields []dcgm.Short, preserveFieldErrors bool) ([]DeviceFieldValues, error) {
	// Reset callbacks take the session write gate, keeping device metadata and
	// cached samples together. Logical invalidation is checked before returning.
	release := AcquireSession(fc.instance)
	defer release()
	generation := SessionGeneration(fc.instance)
	if err := ConnectionError(fc.instance); err != nil {
		return nil, fmt.Errorf("DCGM instance not available: %w", err)
	}
	devices := fc.instance.GetDevices()
	fc.mu.RLock()
	defer fc.mu.RUnlock()

	if fc.lastError != nil {
		return nil, fc.lastError
	}

	result := make([]DeviceFieldValues, 0, len(devices))

	for _, device := range devices {
		deviceValues, exists := fc.values[device.ID]
		if !exists {
			continue
		}

		fieldValues := make([]dcgm.FieldValue_v1, 0, len(fields))
		for _, fieldID := range fields {
			if fieldValue, exists := deviceValues[fieldID]; exists {
				if preserveFieldErrors && fieldValue.Status != dcgm.DCGM_ST_OK {
					fieldValues = append(fieldValues, fieldValue)
					continue
				}
				if isSentinel := CheckSentinel(fieldValue,
					"deviceID", device.ID,
					"uuid", device.UUID,
				); isSentinel {
					continue
				}
				fieldValues = append(fieldValues, fieldValue)
			}
		}

		if len(fieldValues) > 0 {
			result = append(result, DeviceFieldValues{
				DeviceID: device.ID,
				UUID:     device.UUID,
				Values:   fieldValues,
			})
		}
	}

	if generation != SessionGeneration(fc.instance) {
		return nil, ErrDCGMUnavailable
	}
	return result, nil
}
