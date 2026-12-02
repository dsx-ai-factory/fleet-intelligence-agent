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

// Package clock tracks NVIDIA GPU clock frequencies via DCGM.
package clock

import (
	"context"
	"fmt"
	"sync"
	"time"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
)

const Name = "accelerator-nvidia-dcgm-clock"

const (
	defaultHealthCheckInterval = time.Minute
)

var _ components.Component = &component{}

type component struct {
	ctx    context.Context
	cancel context.CancelFunc

	healthCheckInterval time.Duration

	dcgmInstance        nvidiadcgm.Instance
	dcgmHealthCache     *nvidiadcgm.HealthCache
	dcgmFieldValueCache nvidiadcgm.FieldValueReader

	lastMu          sync.RWMutex
	lastCheckResult *checkResult
}

func New(gpudInstance *components.GPUdInstance) (components.Component, error) {
	cctx, ccancel := context.WithCancel(gpudInstance.RootCtx)

	healthCheckInterval := defaultHealthCheckInterval
	if gpudInstance.HealthCheckInterval > 0 {
		healthCheckInterval = gpudInstance.HealthCheckInterval
	}

	c := &component{
		ctx:    cctx,
		cancel: ccancel,

		healthCheckInterval: healthCheckInterval,
		dcgmInstance:        gpudInstance.DCGMInstance,
		dcgmHealthCache:     gpudInstance.DCGMHealthCache,
	}
	if gpudInstance.DCGMFieldValueCache != nil {
		c.dcgmFieldValueCache = gpudInstance.DCGMFieldValueCache
	}

	// Register clock fields with DCGM instance for centralized watching
	if c.dcgmInstance != nil {
		if err := c.dcgmInstance.AddFieldsToWatch(clockFields); err != nil {
			log.Logger.Warnw("failed to register clock fields", "error", err)
		} else {
			log.Logger.Infow("registered clock fields for centralized watching",
				"numFields", len(clockFields))
		}
	}

	return c, nil
}

func (c *component) Name() string { return Name }

func (c *component) Tags() []string {
	return []string{
		"accelerator",
		"gpu",
		"nvidia",
		"dcgm",
		Name,
	}
}

func (c *component) IsSupported() bool {
	if c.dcgmInstance == nil {
		return false
	}
	return c.dcgmInstance.DCGMExists()
}

func (c *component) Start() error {
	go func() {
		ticker := time.NewTicker(c.healthCheckInterval)
		defer ticker.Stop()

		for {
			_ = c.Check()

			select {
			case <-c.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return nil
}

func (c *component) LastHealthStates() apiv1.HealthStates {
	c.lastMu.RLock()
	defer c.lastMu.RUnlock()
	if c.lastCheckResult == nil {
		return apiv1.HealthStates{{
			Time:      metav1.NewTime(time.Now().UTC()),
			Component: Name,
			Name:      Name,
			Health:    apiv1.HealthStateTypeHealthy,
			Reason:    "no data yet",
		}}
	}
	return c.lastCheckResult.HealthStates()
}

func (c *component) Events(ctx context.Context, since time.Time) (apiv1.Events, error) {
	return nil, nil
}

func (c *component) Close() error {
	log.Logger.Debugw("closing component")

	// Field watching is managed by centralized FieldValueCache, no cleanup needed here

	c.cancel()
	metricSnapshot.Clear()
	return nil
}

func (c *component) Check() components.CheckResult {
	finishMetrics := metricSnapshot.Begin(c.ctx)
	defer finishMetrics()

	log.Logger.Infow("checking nvidia gpu clocks via DCGM")

	cr := &checkResult{
		ts: time.Now().UTC(),
	}
	defer func() {
		c.lastMu.Lock()
		c.lastCheckResult = cr
		c.lastMu.Unlock()
	}()

	if c.dcgmInstance == nil {
		cr.health = apiv1.HealthStateTypeHealthy
		cr.reason = "DCGM instance is nil"
		return cr
	}
	if !c.dcgmInstance.DCGMExists() {
		cr.health = apiv1.HealthStateTypeHealthy
		cr.reason = "DCGM library is not loaded"
		return cr
	}

	// Query and export DCGM clock field values for all devices
	deviceValues, err := nvidiadcgm.GetMetricFieldValues(c.dcgmFieldValueCache, clockFields)
	for _, deviceData := range deviceValues {
		for _, fieldValue := range deviceData.Values {
			if !nvidiadcgm.IsValidMetricFieldValue(fieldValue) {
				continue
			}
			// Use valid value
			switch fieldValue.FieldID {
			case dcgm.DCGM_FI_DEV_SM_CLOCK:
				metricDCGMFIDevSMClock.With(prometheus.Labels{
					"uuid": deviceData.UUID,
					"gpu":  fmt.Sprintf("%d", deviceData.DeviceID),
				}).Set(float64(fieldValue.Int64()))
			case dcgm.DCGM_FI_DEV_MEM_CLOCK:
				metricDCGMFIDevMemClock.With(prometheus.Labels{
					"uuid": deviceData.UUID,
					"gpu":  fmt.Sprintf("%d", deviceData.DeviceID),
				}).Set(float64(fieldValue.Int64()))
			case dcgm.DCGM_FI_DEV_CLOCKS_EVENT_REASONS:
				metricDCGMFIDevClocksEventReasons.With(prometheus.Labels{
					"uuid": deviceData.UUID,
					"gpu":  fmt.Sprintf("%d", deviceData.DeviceID),
				}).Set(float64(fieldValue.Int64()))
			}
		}
	}
	if err != nil {
		if nvidiadcgm.IsUnhealthyAPIError(err) {
			cr.health = apiv1.HealthStateTypeUnhealthy
			cr.reason = nvidiadcgm.AppendDCGMErrorType("failed to get DCGM clock fields", err)
		} else {
			// Unknown error - treat as degraded
			cr.health = apiv1.HealthStateTypeDegraded
			cr.reason = fmt.Sprintf("failed to get DCGM clock fields: %v", err)
		}
		cr.err = err
		return cr
	}

	// Clock metrics are informational only - always return healthy
	cr.health = apiv1.HealthStateTypeHealthy
	cr.reason = "clock metrics collected successfully"

	return cr
}

var _ components.CheckResult = &checkResult{}

type checkResult struct {
	ts     time.Time
	err    error
	health apiv1.HealthStateType
	reason string
}

func (cr *checkResult) ComponentName() string {
	return Name
}

func (cr *checkResult) String() string {
	if cr == nil {
		return ""
	}
	return ""
}

func (cr *checkResult) Summary() string {
	if cr == nil {
		return ""
	}
	return cr.reason
}

func (cr *checkResult) HealthStateType() apiv1.HealthStateType {
	if cr == nil {
		return ""
	}
	return cr.health
}

func (cr *checkResult) getError() string {
	if cr == nil || cr.err == nil {
		return ""
	}
	return cr.err.Error()
}

func (cr *checkResult) HealthStates() apiv1.HealthStates {
	if cr == nil {
		return apiv1.HealthStates{
			{
				Time:      metav1.NewTime(time.Now().UTC()),
				Component: Name,
				Name:      Name,
				Health:    apiv1.HealthStateTypeHealthy,
				Reason:    "no data yet",
			},
		}
	}

	state := apiv1.HealthState{
		Time:      metav1.NewTime(cr.ts),
		Component: Name,
		Name:      Name,
		Reason:    cr.reason,
		Error:     cr.getError(),
		Health:    cr.health,
	}

	return apiv1.HealthStates{state}
}
