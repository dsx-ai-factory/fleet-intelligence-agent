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

package collector

import (
	"context"
	"testing"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/config"
)

// TestCollectorPreservesDCGMConnectionFailure protects the existing health
// envelope used to send native connection diagnostics to the backend.
func TestCollectorPreservesDCGMConnectionFailure(t *testing.T) {
	const component = "accelerator-nvidia-dcgm-thermal"
	state := apiv1.HealthState{
		Component: component,
		Health:    apiv1.HealthStateTypeDegraded,
		Reason:    "DCGM unavailable; reconnecting",
		Error:     "Host engine connection invalid/disconnected",
		ExtraInfo: map[string]string{
			"dcgm_state":      "unavailable",
			"dcgm_error_code": "-21",
			"dcgm_error_name": "DCGM_ST_CONNECTION_NOT_VALID",
		},
	}
	registry := &mockRegistry{components: []components.Component{
		&mockComponent{name: component, healthStates: apiv1.HealthStates{state}},
	}}
	collector := New(&config.HealthExporterConfig{IncludeComponentData: true}, nil, nil, registry, "test-machine")

	data, err := collector.Collect(context.Background())
	require.NoError(t, err)
	componentData, ok := data.ComponentData[component].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "Degraded", componentData["health"])
	assert.Equal(t, state.Reason, componentData["reason"])
	assert.Equal(t, state.Error, componentData["error"])
	assert.Equal(t, state.ExtraInfo, componentData["extra_info"])
}
