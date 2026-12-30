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
	"fmt"
	"slices"
	"time"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	persistence "github.com/NVIDIA/fleet-intelligence-sdk/components/accelerator/nvidia/persistence-mode"
	pkgmetrics "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var (
	errDCGMSessionChanged = fmt.Errorf("%w: session changed during collection", nvidiadcgm.ErrDCGMUnavailable)
	errDCGMNoResult       = fmt.Errorf("%w: component returned no collection result", nvidiadcgm.ErrDCGMUnavailable)
)

// dcgmComponent overlays dependency failures on the component's health policy.
// The component continues to own its polling and cleanup.
type dcgmComponent struct {
	components.Component
	gpud   *components.GPUdInstance
	ctx    context.Context
	cancel context.CancelFunc
}

type faultInjectable interface {
	InjectFault(string)
	ClearFault()
}

// faultDCGMComponent retains the optional fault-injection capability.
type faultDCGMComponent struct {
	*dcgmComponent
	fault faultInjectable
}

func (c *faultDCGMComponent) InjectFault(message string) { c.fault.InjectFault(message) }
func (c *faultDCGMComponent) ClearFault()                { c.fault.ClearFault() }

// withDCGMOutput applies one health policy to daemon registration and scans.
// Persistence mode also reads DCGM, although it does not have the dcgm tag.
func withDCGMOutput(init components.InitFunc) components.InitFunc {
	return func(gpud *components.GPUdInstance) (components.Component, error) {
		raw, err := init(gpud)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(raw.Tags(), "dcgm") && raw.Name() != persistence.Name {
			return raw, nil
		}
		ctx, cancel := context.WithCancel(gpud.RootCtx)
		c := &dcgmComponent{Component: raw, gpud: gpud, ctx: ctx, cancel: cancel}
		if registrar, ok := gpud.DCGMInstance.(interface{ RegisterReconnectCallback(func()) }); ok {
			// Clear old series at retirement and before the replacement is published.
			// A Check already in flight can still write after this reset.
			name := raw.Name()
			registrar.RegisterReconnectCallback(func() { pkgmetrics.ResetComponent(name) })
		}
		if fault, ok := raw.(faultInjectable); ok {
			return &faultDCGMComponent{dcgmComponent: c, fault: fault}, nil
		}
		return c, nil
	}
}

// IsSupported keeps DCGM dependency failures visible in scans on GPU hosts.
func (c *dcgmComponent) IsSupported() bool {
	return c.gpud.GPUDetected() || c.Component.IsSupported()
}

func (c *dcgmComponent) Check() components.CheckResult {
	if !c.gpud.GPUDetected() {
		return c.Component.Check()
	}
	generation := nvidiadcgm.SessionGeneration(c.gpud.DCGMInstance)
	if err := c.connectionError(); err != nil {
		return dcgmUnavailable(c.Name(), err)
	}
	result := c.Component.Check()
	if err := c.boundaryError(generation); err != nil {
		return dcgmUnavailable(c.Name(), err)
	}
	if result == nil {
		return dcgmUnavailable(c.Name(), errDCGMNoResult)
	}
	result = decorateDCGMResult(result)
	if err := c.boundaryError(generation); err != nil {
		return dcgmUnavailable(c.Name(), err)
	}
	return result
}

// LastHealthStates retains startup and missing-data behavior while connected.
// A snapshot crossing session replacement cannot describe the current session.
func (c *dcgmComponent) LastHealthStates() apiv1.HealthStates {
	if !c.gpud.GPUDetected() {
		return c.Component.LastHealthStates()
	}
	generation := nvidiadcgm.SessionGeneration(c.gpud.DCGMInstance)
	if err := c.connectionError(); err != nil {
		return dcgmUnavailable(c.Name(), err).HealthStates()
	}
	states := dcgmHealthStates(c.Component.LastHealthStates())
	if err := c.boundaryError(generation); err != nil {
		return dcgmUnavailable(c.Name(), err).HealthStates()
	}
	return states
}

func (c *dcgmComponent) connectionError() error {
	if c.ctx.Err() != nil {
		return nvidiadcgm.ErrDCGMUnavailable
	}
	return nvidiadcgm.ConnectionError(c.gpud.DCGMInstance)
}

func (c *dcgmComponent) boundaryError(generation uint64) error {
	if err := c.connectionError(); err != nil {
		return err
	}
	if generation != nvidiadcgm.SessionGeneration(c.gpud.DCGMInstance) {
		return errDCGMSessionChanged
	}
	return nil
}

// Close remains retryable when native component cleanup needs another call.
func (c *dcgmComponent) Close() error {
	c.cancel()
	return c.Component.Close()
}

type dcgmResult struct {
	components.CheckResult
	states apiv1.HealthStates
}

func (r *dcgmResult) HealthStates() apiv1.HealthStates { return copyDCGMHealthStates(r.states) }

type dcgmDebugResult struct {
	*dcgmResult
	debugger components.CheckResultDebugger
}

func (r *dcgmDebugResult) Debug() string { return r.debugger.Debug() }

func decorateDCGMResult(raw components.CheckResult) components.CheckResult {
	result := &dcgmResult{CheckResult: raw, states: dcgmHealthStates(raw.HealthStates())}
	if debugger, ok := raw.(components.CheckResultDebugger); ok {
		return &dcgmDebugResult{dcgmResult: result, debugger: debugger}
	}
	return result
}

// dcgmHealthStates copies mutable metadata before adding native diagnostics.
func dcgmHealthStates(original apiv1.HealthStates) apiv1.HealthStates {
	states := copyDCGMHealthStates(original)
	for i := range states {
		if states[i].Error == "" {
			continue
		}
		for key, value := range nvidiadcgm.ErrorDetails(errors.New(states[i].Error)) {
			if states[i].ExtraInfo == nil {
				states[i].ExtraInfo = make(map[string]string)
			}
			states[i].ExtraInfo[key] = value
		}
	}
	return states
}

func copyDCGMHealthStates(original apiv1.HealthStates) apiv1.HealthStates {
	states := append(apiv1.HealthStates(nil), original...)
	for i := range states {
		if original[i].ExtraInfo != nil {
			states[i].ExtraInfo = make(map[string]string, len(original[i].ExtraInfo))
			for key, value := range original[i].ExtraInfo {
				states[i].ExtraInfo[key] = value
			}
		}
	}
	return states
}

type dcgmUnavailableResult struct {
	name   string
	states apiv1.HealthStates
}

func dcgmUnavailable(name string, err error) components.CheckResult {
	reason := "DCGM unavailable; reconnecting"
	if errors.Is(err, errDCGMSessionChanged) {
		reason = "DCGM session changed during collection"
	} else if errors.Is(err, errDCGMNoResult) {
		reason = "DCGM component returned no collection result"
	}
	return &dcgmUnavailableResult{name: name, states: apiv1.HealthStates{{
		Time: metav1.NewTime(time.Now().UTC()), Component: name, Name: name,
		Health: apiv1.HealthStateTypeDegraded, Reason: reason, Error: err.Error(),
		ExtraInfo: nvidiadcgm.ErrorDetails(err),
	}}}
}

func (r *dcgmUnavailableResult) ComponentName() string { return r.name }
func (r *dcgmUnavailableResult) String() string        { return r.Summary() }
func (r *dcgmUnavailableResult) Summary() string       { return r.states[0].Reason }
func (r *dcgmUnavailableResult) HealthStateType() apiv1.HealthStateType {
	return apiv1.HealthStateTypeDegraded
}
func (r *dcgmUnavailableResult) HealthStates() apiv1.HealthStates { return r.states }
