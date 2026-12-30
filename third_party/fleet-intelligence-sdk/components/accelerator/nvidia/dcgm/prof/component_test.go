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

package prof

import (
	"context"
	"encoding/binary"
	"fmt"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"math"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	pkgmetrics "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics/scraper"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"
)

func TestNew(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dcgmInst, err := nvidiadcgm.New()
	if err != nil {
		t.Fatalf("failed to create DCGM instance: %v", err)
	}
	defer dcgmInst.Shutdown()

	// Create health cache for testing
	dcgmHealthCache := nvidiadcgm.NewHealthCache(ctx, dcgmInst, time.Minute)
	dcgmFieldValueCache := nvidiadcgm.NewFieldValueCache(ctx, dcgmInst, time.Minute)

	gpudInst := &components.GPUdInstance{
		RootCtx:             ctx,
		DCGMInstance:        dcgmInst,
		DCGMHealthCache:     dcgmHealthCache,
		DCGMFieldValueCache: dcgmFieldValueCache,
		HealthCheckInterval: time.Minute,
	}

	comp, err := New(gpudInst)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	if comp.Name() != Name {
		t.Errorf("expected name %q, got %q", Name, comp.Name())
	}
}

func TestCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dcgmInst, err := nvidiadcgm.New()
	if err != nil {
		t.Fatalf("failed to create DCGM instance: %v", err)
	}
	defer dcgmInst.Shutdown()

	if !dcgmInst.DCGMExists() {
		t.Skip("DCGM not available, skipping test")
	}

	devices := dcgmInst.GetDevices()
	if len(devices) == 0 {
		t.Skip("No GPU devices found, skipping test")
	}

	// Create health cache for testing
	dcgmHealthCache := nvidiadcgm.NewHealthCache(ctx, dcgmInst, time.Minute)
	dcgmFieldValueCache := nvidiadcgm.NewFieldValueCache(ctx, dcgmInst, time.Minute)

	gpudInst := &components.GPUdInstance{
		RootCtx:             ctx,
		DCGMInstance:        dcgmInst,
		DCGMHealthCache:     dcgmHealthCache,
		DCGMFieldValueCache: dcgmFieldValueCache,
		HealthCheckInterval: time.Minute,
	}

	comp, err := New(gpudInst)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	// Note: Prof component creates its own field group and queries DCGM directly.
	// It does not use the shared field cache, so we don't need to set it up.

	// Perform check - this will query DCGM and update metrics
	result := comp.Check()
	if result == nil {
		t.Fatal("Check() returned nil")
	}

	if result.ComponentName() != Name {
		t.Errorf("ComponentName() = %q, want %q", result.ComponentName(), Name)
	}

	healthType := result.HealthStateType()
	t.Logf("Health state: %v, Summary: %s", healthType, result.Summary())

	// Profiling component should return healthy if setup succeeded
	// If there was a setup error (e.g., duplicate field group from previous test), it will be Degraded
	if healthType != apiv1.HealthStateTypeHealthy && healthType != apiv1.HealthStateTypeDegraded {
		t.Errorf("HealthStateType() = %v, want Healthy or Degraded", healthType)
	}

	// Only verify metrics if component is healthy (setup succeeded)
	if healthType != apiv1.HealthStateTypeHealthy {
		t.Logf("Skipping metrics verification - component is %v due to setup error", healthType)
		return
	}

	// Now verify that metrics were actually set in Prometheus by the Check() call
	t.Logf("\n=== Verifying Prometheus Metrics Were Set ===")

	// Use pkg/metrics scraper to gather metrics
	promScraper, err := scraper.NewPrometheusScraper(pkgmetrics.DefaultGatherer())
	if err != nil {
		t.Fatalf("Failed to create Prometheus scraper: %v", err)
	}

	metrics, err := promScraper.Scrape(ctx)
	if err != nil {
		t.Fatalf("Failed to scrape metrics: %v", err)
	}

	// Look for our profiling metrics
	profilingMetricsFound := map[string]int{
		"dcgm_fi_prof_gr_engine_active":   0,
		"dcgm_fi_prof_sm_active":          0,
		"dcgm_fi_prof_sm_occupancy":       0,
		"dcgm_fi_prof_pipe_tensor_active": 0,
		"dcgm_fi_prof_dram_active":        0,
		"dcgm_fi_prof_pipe_fp64_active":   0,
		"dcgm_fi_prof_pipe_fp32_active":   0,
		"dcgm_fi_prof_pipe_fp16_active":   0,
		"dcgm_fi_prof_pcie_tx_bytes":      0,
		"dcgm_fi_prof_pcie_rx_bytes":      0,
		"dcgm_fi_prof_nvlink_tx_bytes":    0,
		"dcgm_fi_prof_nvlink_rx_bytes":    0,
	}

	totalFound := 0
	for _, metric := range metrics {
		if metric.Component != Name {
			continue
		}

		if _, exists := profilingMetricsFound[metric.Name]; !exists {
			t.Logf("  [SKIP] unexpected metric %s", metric.Name)
			continue
		}

		uuid := metric.Labels["uuid"]
		t.Logf("  [OK] %s (uuid=%s): %.4f", metric.Name, uuid, metric.Value)
		profilingMetricsFound[metric.Name]++
		totalFound++
	}

	if totalFound == 0 {
		// Check if profiling is unavailable
		summary := result.Summary()
		if summary == "profiling field group not created (module unavailable)" {
			t.Logf("No profiling metrics were recorded (profiling module unavailable)")
		} else {
			t.Fatalf("no profiling metrics were recorded")
		}
	}

	for metricName, count := range profilingMetricsFound {
		if count == 0 {
			t.Logf("Metric %s was not found in Prometheus registry (likely unsupported on this hardware)", metricName)
			continue
		}
		t.Logf("Found %d instance(s) of metric %s", count, metricName)
	}
}

// TestSetupFailureHandling verifies that a recorded field setup failure is
// returned as Degraded by Check().
func TestSetupFailureHandling(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Use a mock instance that reports DCGM exists but will fail CGO calls
	// Since we can't actually trigger FieldGroupCreate failures without CGO,
	// this test documents the expected behavior when setupDegradedReason is set.
	mockInstance := &mockDCGMInstance{dcgmExists: false}

	gpudInst := &components.GPUdInstance{
		RootCtx:             ctx,
		DCGMInstance:        mockInstance,
		HealthCheckInterval: time.Minute,
	}

	// Create component - with dcgmExists=false, it bypasses CGO setup
	comp, err := New(gpudInst)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	// Manually record the terminal state so this test can exercise reporting
	// without invoking DCGM's package-level CGO setup functions.
	c := comp.(*component)
	c.fieldSetupComplete = true
	c.setupDegradedReason = "failed to create DCGM profiling field group: mock error"

	// Now enable DCGMExists so Check() proceeds past the early guards
	mockInstance.dcgmExists = true

	// Check should return Degraded with the setup error reason
	result := comp.Check()
	if result == nil {
		t.Fatal("Check() returned nil")
	}

	healthType := result.HealthStateType()
	if healthType != apiv1.HealthStateTypeDegraded {
		t.Errorf("HealthStateType() = %v, want %v", healthType, apiv1.HealthStateTypeDegraded)
	}

	summary := result.Summary()
	if summary != "failed to create DCGM profiling field group: mock error" {
		t.Errorf("Summary() = %q, want setup error message", summary)
	}

	t.Logf("Setup failure correctly returned Degraded: %s", summary)
	states := c.LastHealthStates()
	require.NoError(t, c.Close())
	require.Same(t, result, c.Check())
	require.Equal(t, states, c.LastHealthStates())
}

func TestCheckAttemptsDeferredSetupAfterDCGMReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mockInstance := &mockDCGMInstance{dcgmExists: false}
	comp, err := New(&components.GPUdInstance{
		RootCtx:             ctx,
		DCGMInstance:        mockInstance,
		HealthCheckInterval: time.Minute,
	})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	c := comp.(*component)
	if c.fieldSetupComplete {
		t.Fatal("profiling field setup was attempted while DCGM was unavailable")
	}

	c.setupDegradedReason = "previous field setup failure"
	mockInstance.dcgmExists = true
	result := comp.Check()
	if !c.fieldSetupComplete {
		t.Fatal("profiling field setup was not attempted after DCGM became available")
	}
	if result.HealthStateType() != apiv1.HealthStateTypeHealthy {
		t.Fatalf("HealthStateType() = %v, want Healthy", result.HealthStateType())
	}
}

// TestNoWatchedFieldsReturnsHealthy verifies that when no profiling fields
// are supported by the hardware, the component returns Healthy (not Degraded).
func TestNoWatchedFieldsReturnsHealthy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mockInstance := &mockDCGMInstance{dcgmExists: true}

	gpudInst := &components.GPUdInstance{
		RootCtx:             ctx,
		DCGMInstance:        mockInstance,
		HealthCheckInterval: time.Minute,
	}

	comp, err := New(gpudInst)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	// Component should have no watched fields (hardware doesn't support profiling)
	c := comp.(*component)
	if len(c.watchedFields) != 0 {
		t.Fatalf("Expected no watched fields, got %d", len(c.watchedFields))
	}

	// Check should return Healthy (not Degraded) because no fields is a valid state
	result := comp.Check()
	if result == nil {
		t.Fatal("Check() returned nil")
	}

	healthType := result.HealthStateType()
	if healthType != apiv1.HealthStateTypeHealthy {
		t.Errorf("HealthStateType() = %v, want %v", healthType, apiv1.HealthStateTypeHealthy)
	}

	t.Logf("No watched fields correctly returned Healthy: %s", result.Summary())
}

func TestCheckReadsAllCachedFieldsAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		comp, err := New(&components.GPUdInstance{
			RootCtx: context.Background(), HealthCheckInterval: 30 * time.Second,
			DCGMIntervals: nvidiadcgm.CollectionIntervals{FieldProfiles: map[dcgm.Short]nvidiadcgm.FieldProfile{1110: nvidiadcgm.ExtendedProfile}},
		})
		require.NoError(t, err)
		c := comp.(*component)
		c.dcgmInstance = &mockDCGMInstance{dcgmExists: true, devices: []nvidiadcgm.DeviceInfo{{ID: 0}}}
		c.fieldSetupComplete = true
		c.watchedFields = []dcgm.Short{100, 1200}
		defer func() { require.NoError(t, c.Close()) }()
		var reads [][]dcgm.Short
		fail := true
		c.readFields = func(_ dcgm.Field_Entity_Group, _ uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
			reads = append(reads, append([]dcgm.Short(nil), fields...))
			if fail {
				return nil, fmt.Errorf("read failed")
			}
			return nil, nil
		}
		c.Check()
		time.Sleep(30 * time.Second)
		fail = false
		require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType())
		time.Sleep(30 * time.Second)
		c.Check()
		require.Equal(t, [][]dcgm.Short{c.watchedFields, c.watchedFields, c.watchedFields}, reads)

		require.NoError(t, c.Close())
		require.NoError(t, c.Close())
		time.Sleep(time.Hour)
		c.Check()
		require.Len(t, reads, 3)
	})
}

func TestCloseDoesNotWaitForCachedRead(t *testing.T) {
	comp, err := New(&components.GPUdInstance{RootCtx: context.Background()})
	require.NoError(t, err)
	c := comp.(*component)
	previous := &checkResult{ts: time.Unix(100, 0).UTC(), health: apiv1.HealthStateTypeDegraded, reason: "previous check failed", err: context.DeadlineExceeded}
	c.lastCheckResult = previous
	states := previous.HealthStates()
	c.dcgmInstance = &mockDCGMInstance{dcgmExists: true, devices: []nvidiadcgm.DeviceInfo{{ID: 0}}}
	c.fieldSetupComplete = true
	c.watchedFields = []dcgm.Short{dcgm.DCGM_FI_PROF_SM_ACTIVE}
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		close(entered)
		<-release
		// Cleanup can invalidate watches while this read is blocked. A canceled
		// check must not restart the process because of that late teardown error.
		return nil, fmt.Errorf("dcgm request failed with error code %d", dcgm.DCGM_ST_NOT_WATCHED)
	}
	checked := make(chan components.CheckResult, 1)
	go func() { checked <- c.Check() }()
	<-entered
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	<-c.ctx.Done()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close waited for a blocked cached read")
	}
	unblock()
	require.Equal(t, states, (<-checked).HealthStates(), "an interrupted check must preserve the prior assessment")
	require.NoError(t, c.Close())
	require.Equal(t, states, c.Check().HealthStates())
	require.Equal(t, states, c.LastHealthStates())
}

func TestStoppedBeforeFirstCheckReturnsInitializing(t *testing.T) {
	comp, err := New(&components.GPUdInstance{RootCtx: context.Background()})
	require.NoError(t, err)
	c := comp.(*component)
	require.NoError(t, c.Close())
	for range 2 {
		result := c.Check()
		require.Equal(t, apiv1.HealthStateTypeInitializing, result.HealthStateType())
		require.Equal(t, "collector stopped before a check completed", result.Summary())
		require.Nil(t, c.lastCheckResult, "a stopped call must not publish a health assessment")
	}
}

type reconnectProfilingInstance struct {
	mockDCGMInstance
	callback func()
}

func (m *reconnectProfilingInstance) RegisterReconnectCallback(callback func()) {
	m.callback = callback
}

func TestProfilingReconnectResetsSessionResources(t *testing.T) {
	inst := &reconnectProfilingInstance{}
	comp, err := New(&components.GPUdInstance{RootCtx: context.Background(), DCGMInstance: inst})
	require.NoError(t, err)
	c := comp.(*component)
	defer func() { require.NoError(t, c.Close()) }()
	require.NotNil(t, inst.callback)
	c.fieldWatches = nvidiadcgm.NewFieldWatches([]dcgm.Short{100, 1200}, 30*time.Second, c.watchIntervals)
	watches := c.fieldWatches
	c.fieldSetupComplete = true
	c.watchedFields = []dcgm.Short{100, 1200}
	c.setupDegradedReason = "old session error"
	inst.callback()
	require.Same(t, watches, c.fieldWatches)
	require.Equal(t, []dcgm.Short{100, 1200}, c.fieldWatches.Fields())
	require.False(t, c.fieldSetupComplete)
	require.Empty(t, c.watchedFields)
	require.Empty(t, c.setupDegradedReason)
	require.NoError(t, c.Close())
	inst.callback()
	require.Equal(t, apiv1.HealthStateTypeInitializing, c.Check().HealthStateType())
}

func TestProfilingTransientAndEmptyReadsReturnHealthy(t *testing.T) {
	comp, err := New(&components.GPUdInstance{RootCtx: context.Background()})
	require.NoError(t, err)
	c := comp.(*component)
	defer func() { require.NoError(t, c.Close()) }()
	c.dcgmInstance = &mockDCGMInstance{dcgmExists: true, devices: []nvidiadcgm.DeviceInfo{{ID: 0}}}
	c.fieldSetupComplete = true
	c.watchedFields = []dcgm.Short{100, 1200}
	readErr := fmt.Errorf("dcgm request failed with error code %d", dcgm.DCGM_ST_NVML_ERROR)
	c.readFields = func(_ dcgm.Field_Entity_Group, _ uint, fields []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		require.Equal(t, c.watchedFields, fields)
		return nil, readErr
	}
	require.Equal(t, apiv1.HealthStateTypeUnhealthy, c.Check().HealthStateType())
	readErr = fmt.Errorf("dcgm request failed with error code %d", dcgm.DCGM_ST_NO_DATA)
	require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType(), "transient errors are skipped")
	readErr = fmt.Errorf("dcgm request failed with error code %d", dcgm.DCGM_ST_NVML_ERROR)
	require.Equal(t, apiv1.HealthStateTypeUnhealthy, c.Check().HealthStateType())
	readErr = nil
	require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType(), "an empty value list is not an API error")
	readErr = fmt.Errorf("dcgm request failed with error code %d", dcgm.DCGM_ST_NVML_ERROR)
	require.Equal(t, apiv1.HealthStateTypeUnhealthy, c.Check().HealthStateType())
	c.dcgmInstance = &mockDCGMInstance{dcgmExists: true}
	require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType(), "no devices produces no read error")
}

// This gate models reconnect's exclusive session publication. A blocked read
// must hold neither this gate nor setupMu, and its old batch must be discarded.
type readLockProfilingInstance struct {
	reconnectProfilingInstance
	gate sync.RWMutex
}

func (m *readLockProfilingInstance) AcquireSession() func() { m.gate.RLock(); return m.gate.RUnlock }

func TestReconnectCanResetDuringCachedRead(t *testing.T) {
	inst := &readLockProfilingInstance{}
	inst.dcgmExists = true
	inst.devices = []nvidiadcgm.DeviceInfo{{ID: 9876, UUID: "lock-test"}}
	comp, err := New(&components.GPUdInstance{RootCtx: context.Background(), DCGMInstance: inst})
	require.NoError(t, err)
	c := comp.(*component)
	defer func() { require.NoError(t, c.Close()) }()
	c.fieldSetupComplete = true
	c.watchedFields = []dcgm.Short{dcgm.DCGM_FI_PROF_SM_ACTIVE}
	previous := &checkResult{ts: time.Unix(100, 0), health: apiv1.HealthStateTypeHealthy, reason: "previous assessment"}
	c.lastCheckResult = previous
	gauge := metricDCGMFIProfSmActive.With(prometheus.Labels{"uuid": "lock-test", "gpu": "9876"})
	gauge.Set(5)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		close(entered)
		<-release
		value := dcgm.FieldValue_v1{FieldID: dcgm.DCGM_FI_PROF_SM_ACTIVE, FieldType: dcgm.DCGM_FT_DOUBLE}
		binary.LittleEndian.PutUint64(value.Value[:], math.Float64bits(99))
		return []dcgm.FieldValue_v1{value}, nil
	}
	checked := make(chan components.CheckResult, 1)
	go func() { checked <- c.Check() }()
	<-entered
	reset := make(chan struct{})
	go func() { inst.gate.Lock(); inst.callback(); inst.gate.Unlock(); close(reset) }()
	select {
	case <-reset:
	case <-time.After(2 * time.Second):
		t.Fatal("reconnect waited for a blocked cached read")
	}
	require.False(t, c.fieldSetupComplete)
	unblock()
	require.Same(t, previous, <-checked)
	require.Same(t, previous, c.lastCheckResult)
	raw := &dto.Metric{}
	require.NoError(t, gauge.Write(raw))
	require.Equal(t, float64(5), raw.GetGauge().GetValue(), "old-session values must not update gauges")
	// A later check can publish from the new generation, even with reused IDs.
	c.setupMu.Lock()
	c.fieldSetupComplete = true
	c.watchedFields = []dcgm.Short{dcgm.DCGM_FI_PROF_SM_ACTIVE}
	c.setupMu.Unlock()
	c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) { return nil, nil }
	require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType())
	require.NotSame(t, previous, c.lastCheckResult)
}

// A late error from a retired native batch must not terminate FI or replace its assessment.
func TestProfilingLateSessionErrorAfterResetIsDiscarded(t *testing.T) {
	comp, err := New(&components.GPUdInstance{RootCtx: context.Background()})
	require.NoError(t, err)
	c := comp.(*component)
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	c.dcgmInstance = &mockDCGMInstance{dcgmExists: true, devices: []nvidiadcgm.DeviceInfo{{ID: 0}}}
	c.fieldSetupComplete = true
	c.watchedFields = []dcgm.Short{dcgm.DCGM_FI_PROF_SM_ACTIVE}
	previous := &checkResult{ts: time.Unix(100, 0), health: apiv1.HealthStateTypeHealthy, reason: "previous assessment"}
	c.lastCheckResult = previous
	c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		c.resetAfterReconnect()
		return nil, fmt.Errorf("dcgm request failed with error code %d", dcgm.DCGM_ST_NOT_WATCHED)
	}
	require.Same(t, previous, c.Check())
	require.Same(t, previous, c.lastCheckResult)
}

func TestCanceledProfilingCollectorForgetsRetiredSessionResources(t *testing.T) {
	comp, err := New(&components.GPUdInstance{RootCtx: context.Background()})
	require.NoError(t, err)
	c := comp.(*component)
	// Model selection and watch ownership retained after a failed native Close.
	c.fieldWatches = nvidiadcgm.NewFieldWatches([]dcgm.Short{100, 1200}, time.Minute, c.watchIntervals)
	c.watchedFields = []dcgm.Short{100, 1200}
	c.fieldSetupComplete = true
	previous := &checkResult{ts: time.Unix(100, 0), health: apiv1.HealthStateTypeDegraded, reason: "previous assessment"}
	c.lastCheckResult = previous
	generation := c.resetGeneration
	c.cancel()
	c.resetAfterReconnect()
	require.Equal(t, generation+1, c.resetGeneration)
	require.Empty(t, c.watchedFields)
	require.False(t, c.fieldSetupComplete)
	require.Equal(t, []dcgm.Short{100, 1200}, c.fieldWatches.Fields(), "retain configuration, not native handles")
	require.Same(t, previous, c.lastCheckResult, "retirement must not restart health publication after cancellation")
	require.NoError(t, c.Close())
	require.NoError(t, c.Close())
}

type epochProfilingInstance struct {
	mockDCGMInstance
	epoch uint64
}

func (i *epochProfilingInstance) SessionGeneration() uint64 { return i.epoch }

func TestLogicalSessionInvalidationDiscardsCachedReadBeforeReset(t *testing.T) {
	inst := &epochProfilingInstance{epoch: 1}
	inst.dcgmExists = true
	inst.devices = []nvidiadcgm.DeviceInfo{{ID: 9877, UUID: "logical-epoch-test"}}
	comp, err := New(&components.GPUdInstance{RootCtx: context.Background(), DCGMInstance: inst})
	require.NoError(t, err)
	c := comp.(*component)
	c.fieldSetupComplete = true
	c.watchedFields = []dcgm.Short{dcgm.DCGM_FI_PROF_SM_ACTIVE}
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	gauge := metricDCGMFIProfSmActive.With(prometheus.Labels{"uuid": "logical-epoch-test", "gpu": "9877"})
	gauge.Set(5)
	previous := &checkResult{ts: time.Unix(100, 0), health: apiv1.HealthStateTypeHealthy, reason: "previous assessment"}
	c.lastCheckResult = previous
	c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) {
		inst.epoch++
		value := dcgm.FieldValue_v1{FieldID: dcgm.DCGM_FI_PROF_SM_ACTIVE, FieldType: dcgm.DCGM_FT_DOUBLE}
		binary.LittleEndian.PutUint64(value.Value[:], math.Float64bits(99))
		return []dcgm.FieldValue_v1{value}, nil
	}
	require.Same(t, previous, c.Check())
	require.Zero(t, c.resetGeneration, "this check did not run a local reset callback")
	raw := &dto.Metric{}
	require.NoError(t, gauge.Write(raw))
	require.Equal(t, float64(5), raw.GetGauge().GetValue(), "invalidated native results must not publish into another session")
}

func TestNativeReadFailurePreservesError(t *testing.T) {
	for _, native := range []*dcgm.Error{{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID}, {Code: dcgm.DCGM_ST_TIMEOUT}} {
		t.Run(fmt.Sprint(native.Code), func(t *testing.T) {
			comp, err := New(&components.GPUdInstance{RootCtx: context.Background(), GPUHardwarePresent: true, DCGMInstance: &mockDCGMInstance{dcgmExists: true, devices: []nvidiadcgm.DeviceInfo{{ID: 0, UUID: "ready-test"}}}})
			require.NoError(t, err)
			c := comp.(*component)
			t.Cleanup(func() { require.NoError(t, c.Close()) })
			c.fieldSetupComplete = true
			c.watchedFields = []dcgm.Short{dcgm.DCGM_FI_PROF_SM_ACTIVE}
			failure := fmt.Errorf("native read failed: %w", native)
			c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) { return nil, failure }
			result := c.Check()
			require.Equal(t, apiv1.HealthStateTypeDegraded, result.HealthStateType())
			require.ErrorIs(t, result.(*checkResult).err, failure)
			state := result.HealthStates()[0]
			require.Equal(t, failure.Error(), state.Error)
			c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) { return nil, nil }
			require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType())
		})
	}
}

func TestProfilingCapabilityErrorsDoNotHideConnectionFailures(t *testing.T) {
	for _, test := range []struct {
		name        string
		err         error
		unsupported bool
	}{
		{name: "hardware unsupported", err: fmt.Errorf("discovery failed: %w", &dcgm.Error{Code: dcgm.DCGM_ST_PROFILING_NOT_SUPPORTED}), unsupported: true},
		{name: "module absent", err: fmt.Errorf("error getting supported metric groups: This request is serviced by a module of DCGM that is not currently loaded"), unsupported: true},
		{name: "timeout", err: fmt.Errorf("discovery failed: %w", &dcgm.Error{Code: dcgm.DCGM_ST_TIMEOUT})},
		{name: "disconnected", err: fmt.Errorf("discovery failed: %w", &dcgm.Error{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID})},
		{name: "unknown failure", err: fmt.Errorf("discovery failed")},
	} {
		t.Run(test.name, func(t *testing.T) { require.Equal(t, test.unsupported, profilingUnsupported(test.err)) })
	}
}
