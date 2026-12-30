// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package registry

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	persistence "github.com/NVIDIA/fleet-intelligence-sdk/components/accelerator/nvidia/persistence-mode"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"
)

type healthOutputInstance struct {
	nvidiadcgm.Instance
	generation atomic.Uint64
	mu         sync.Mutex
	err        error
	callbacks  []func()
}

func (i *healthOutputInstance) SessionGeneration() uint64 { return i.generation.Load() }
func (i *healthOutputInstance) DCGMExists() bool          { return i.ConnectionError() == nil }
func (i *healthOutputInstance) ConnectionError() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.err
}
func (i *healthOutputInstance) RegisterReconnectCallback(callback func()) {
	i.mu.Lock()
	i.callbacks = append(i.callbacks, callback)
	i.mu.Unlock()
}
func (i *healthOutputInstance) transition(err error) {
	i.mu.Lock()
	i.err = err
	i.generation.Add(1)
	callbacks := append([]func(){}, i.callbacks...)
	i.mu.Unlock()
	for _, callback := range callbacks {
		callback()
	}
}

type healthOutputComponent struct {
	name      string
	tags      []string
	supported bool
	check     func() components.CheckResult
	close     func() error
	closes    atomic.Int32
	mu        sync.Mutex
	last      components.CheckResult
}

func (c *healthOutputComponent) Name() string      { return c.name }
func (c *healthOutputComponent) Tags() []string    { return c.tags }
func (c *healthOutputComponent) IsSupported() bool { return c.supported }
func (c *healthOutputComponent) Start() error      { return nil }
func (c *healthOutputComponent) Check() components.CheckResult {
	result := c.check()
	c.mu.Lock()
	c.last = result
	c.mu.Unlock()
	return result
}
func (c *healthOutputComponent) LastHealthStates() apiv1.HealthStates {
	c.mu.Lock()
	last := c.last
	c.mu.Unlock()
	if last == nil {
		return healthOutputHealthy().HealthStates()
	}
	return last.HealthStates()
}
func (c *healthOutputComponent) Events(context.Context, time.Time) (apiv1.Events, error) {
	return nil, nil
}
func (c *healthOutputComponent) Close() error {
	c.closes.Add(1)
	if c.close != nil {
		return c.close()
	}
	return nil
}

type healthOutputResult struct {
	states   apiv1.HealthStates
	snapshot func() apiv1.HealthStates
}

func (*healthOutputResult) ComponentName() string { return "test" }
func (*healthOutputResult) String() string        { return "component details" }
func (*healthOutputResult) Summary() string       { return "component summary" }
func (r *healthOutputResult) HealthStateType() apiv1.HealthStateType {
	return r.states[0].Health
}
func (r *healthOutputResult) HealthStates() apiv1.HealthStates {
	if r.snapshot != nil {
		return r.snapshot()
	}
	return r.states
}

type healthOutputDebugResult struct{ *healthOutputResult }

func (*healthOutputDebugResult) Debug() string { return "component debug" }

func healthOutputHealthy() *healthOutputResult {
	return &healthOutputResult{states: apiv1.HealthStates{{
		Component: "test", Name: "test", Health: apiv1.HealthStateTypeHealthy,
		Reason: "no data yet", ExtraInfo: map[string]string{"evidence": "preserved"},
	}}}
}

func healthOutputFixture(t *testing.T, gpu bool) (components.Component, *healthOutputComponent, *healthOutputInstance) {
	t.Helper()
	instance := &healthOutputInstance{Instance: nvidiadcgm.NewNoOp()}
	instance.generation.Store(1)
	raw := &healthOutputComponent{name: t.Name(), tags: []string{"dcgm"}, check: func() components.CheckResult { return healthOutputHealthy() }}
	wrapped, err := withDCGMOutput(func(*components.GPUdInstance) (components.Component, error) {
		return raw, nil
	})(&components.GPUdInstance{RootCtx: context.Background(), DCGMInstance: instance, GPUHardwarePresent: gpu})
	require.NoError(t, err)
	t.Cleanup(func() { _ = wrapped.Close() })
	return wrapped, raw, instance
}

func TestDCGMHealthConnectionFailureAndRecovery(t *testing.T) {
	c, raw, instance := healthOutputFixture(t, true)
	startup := c.LastHealthStates()
	require.Equal(t, apiv1.HealthStateTypeHealthy, startup[0].Health)
	require.Equal(t, "no data yet", startup[0].Reason)
	require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType())
	failure := errors.Join(nvidiadcgm.ErrDCGMUnavailable, errors.New("Host engine connection invalid/disconnected"))
	instance.transition(failure)
	require.True(t, c.IsSupported(), "scans must include DCGM failures when GPU hardware is present")
	for _, states := range []apiv1.HealthStates{c.LastHealthStates(), c.Check().HealthStates()} {
		require.Equal(t, apiv1.HealthStateTypeDegraded, states[0].Health)
		require.Equal(t, "DCGM unavailable; reconnecting", states[0].Reason)
		require.Equal(t, failure.Error(), states[0].Error)
		require.Equal(t, map[string]string{
			"dcgm_state": "unavailable", "dcgm_error_code": "-21", "dcgm_error_name": "DCGM_ST_CONNECTION_NOT_VALID",
		}, states[0].ExtraInfo)
	}
	instance.transition(nil)
	require.Equal(t, raw.LastHealthStates(), c.LastHealthStates(), "recovery retains existing health before another check")
	require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType())
	missing := healthOutputHealthy()
	missing.states[0].Reason = "field is unavailable"
	raw.check = func() components.CheckResult { return missing }
	require.Equal(t, missing.states, c.Check().HealthStates(), "missing samples retain the component's normal policy")
}

func TestDCGMHealthRejectsCheckAcrossRecovery(t *testing.T) {
	c, raw, instance := healthOutputFixture(t, true)
	started, release := make(chan struct{}), make(chan struct{})
	raw.check = func() components.CheckResult {
		close(started)
		<-release
		return healthOutputHealthy()
	}
	finished := make(chan components.CheckResult, 1)
	go func() { finished <- c.Check() }()
	<-started
	// Recovery must remain free to proceed while a component check is blocked.
	instance.transition(&dcgm.Error{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID})
	instance.transition(nil)
	close(release)
	result := <-finished
	require.Equal(t, apiv1.HealthStateTypeDegraded, result.HealthStateType())
	require.Equal(t, "DCGM session changed during collection", result.HealthStates()[0].Reason)
	require.Equal(t, "unavailable", result.HealthStates()[0].ExtraInfo["dcgm_state"])
}

func TestDCGMHealthRejectsSnapshotsAcrossRecovery(t *testing.T) {
	for _, check := range []bool{false, true} {
		name := "last health states"
		if check {
			name = "check result snapshot"
		}
		t.Run(name, func(t *testing.T) {
			c, raw, instance := healthOutputFixture(t, true)
			result := healthOutputHealthy()
			started, release := make(chan struct{}), make(chan struct{})
			result.snapshot = func() apiv1.HealthStates {
				close(started)
				<-release
				return result.states
			}
			raw.last = result
			raw.check = func() components.CheckResult { return result }
			finished := make(chan apiv1.HealthStates, 1)
			go func() {
				if check {
					finished <- c.Check().HealthStates()
				} else {
					finished <- c.LastHealthStates()
				}
			}()
			<-started
			instance.transition(&dcgm.Error{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID})
			instance.transition(nil)
			close(release)
			states := <-finished
			require.Equal(t, apiv1.HealthStateTypeDegraded, states[0].Health)
			require.Equal(t, "DCGM session changed during collection", states[0].Reason)
		})
	}
}

func TestDCGMHealthPreservesDiagnosticsAndDebugger(t *testing.T) {
	c, raw, _ := healthOutputFixture(t, true)
	result := healthOutputHealthy()
	result.states[0].Health = apiv1.HealthStateTypeDegraded
	result.states[0].Error = "DCGM request failed with error code -11"
	raw.check = func() components.CheckResult { return &healthOutputDebugResult{healthOutputResult: result} }
	checked := c.Check()
	require.Equal(t, "component summary", checked.Summary())
	require.Equal(t, "component details", checked.String())
	require.Equal(t, "component debug", checked.(components.CheckResultDebugger).Debug())
	require.Equal(t, "-11", checked.HealthStates()[0].ExtraInfo["dcgm_error_code"])
	states := c.LastHealthStates()
	require.Equal(t, "preserved", states[0].ExtraInfo["evidence"])
	states[0].ExtraInfo["evidence"] = "mutated"
	require.Equal(t, "preserved", c.LastHealthStates()[0].ExtraInfo["evidence"])
	require.Equal(t, map[string]string{"evidence": "preserved"}, result.states[0].ExtraInfo)
}

func TestDCGMHealthNoGPUPreservesRawBehavior(t *testing.T) {
	c, raw, instance := healthOutputFixture(t, false)
	instance.transition(nvidiadcgm.ErrDCGMUnavailable)
	require.Equal(t, raw.LastHealthStates(), c.LastHealthStates())
	checked := c.Check()
	require.Same(t, raw.last, checked)
	require.False(t, c.IsSupported())
}

type healthOutputFaultComponent struct {
	*healthOutputComponent
	message string
}

func (c *healthOutputFaultComponent) InjectFault(message string) { c.message = message }
func (c *healthOutputFaultComponent) ClearFault()                { c.message = "" }

func TestDCGMHealthInitializationPreservesCapabilities(t *testing.T) {
	for _, name := range []string{"tagged dcgm", persistence.Name} {
		t.Run(name, func(t *testing.T) {
			tags := []string{"dcgm"}
			if name == persistence.Name {
				tags = nil
			}
			raw := &healthOutputFaultComponent{healthOutputComponent: &healthOutputComponent{name: name, tags: tags}}
			wrapped, err := withDCGMOutput(func(*components.GPUdInstance) (components.Component, error) { return raw, nil })(
				&components.GPUdInstance{RootCtx: context.Background(), DCGMInstance: nvidiadcgm.NewNoOp(), GPUHardwarePresent: true},
			)
			require.NoError(t, err)
			defer wrapped.Close()
			fault := wrapped.(interface {
				InjectFault(string)
				ClearFault()
			})
			fault.InjectFault("injected")
			require.Equal(t, "injected", raw.message)
			fault.ClearFault()
			require.Empty(t, raw.message)
			require.Equal(t, apiv1.HealthStateTypeDegraded, wrapped.Check().HealthStateType())
		})
	}
	t.Run("ordinary component", func(t *testing.T) {
		raw := &healthOutputComponent{name: "cpu"}
		wrapped, err := withDCGMOutput(func(*components.GPUdInstance) (components.Component, error) { return raw, nil })(nil)
		require.NoError(t, err)
		require.Same(t, raw, wrapped)
	})
	t.Run("initializer error", func(t *testing.T) {
		failure := errors.New("initialization failed")
		_, err := withDCGMOutput(func(*components.GPUdInstance) (components.Component, error) { return nil, failure })(nil)
		require.ErrorIs(t, err, failure)
	})
	c, _, _ := healthOutputFixture(t, true)
	_, injectable := c.(interface{ InjectFault(string) })
	require.False(t, injectable)
	_, debugger := c.Check().(components.CheckResultDebugger)
	require.False(t, debugger)
}

func TestDCGMHealthCloseRetriesCleanup(t *testing.T) {
	c, raw, _ := healthOutputFixture(t, true)
	failure := errors.New("native cleanup failed")
	raw.close = func() error {
		if raw.closes.Load() == 1 {
			return failure
		}
		return nil
	}
	require.ErrorIs(t, c.Close(), failure)
	require.NoError(t, c.Close())
	require.Equal(t, int32(2), raw.closes.Load())
}

func TestDCGMHealthRegisteredConstructorsIncludeDisconnectedScans(t *testing.T) {
	for _, name := range []string{"accelerator-nvidia-dcgm-thermal", persistence.Name} {
		t.Run(name, func(t *testing.T) {
			entry := GetComponent(name)
			require.NotNil(t, entry)
			component, err := entry.InitFunc(&components.GPUdInstance{
				RootCtx: context.Background(), DCGMInstance: nvidiadcgm.NewNoOp(), GPUHardwarePresent: true,
			})
			require.NoError(t, err)
			defer component.Close()
			require.True(t, component.IsSupported())
			require.Equal(t, apiv1.HealthStateTypeDegraded, component.Check().HealthStateType())
			require.Equal(t, "unavailable", component.LastHealthStates()[0].ExtraInfo["dcgm_state"])
		})
	}
}
