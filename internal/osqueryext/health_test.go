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

package osqueryext

import (
	"testing"
	"time"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func healthFixture() []ComponentHealth {
	at := metav1.NewTime(time.Unix(1_800_000_000, 0))
	return []ComponentHealth{
		{Component: "cpu", States: apiv1.HealthStates{{Name: "cpu", Health: apiv1.HealthStateTypeHealthy}}},
		{
			Component: "accelerator-nvidia-error-xid",
			States: apiv1.HealthStates{{
				Name:   "error-xid",
				Health: apiv1.HealthStateTypeUnhealthy,
				Reason: "XID 79 detected",
				Time:   at,
				Incidents: []apiv1.HealthStateIncident{
					{EntityID: "GPU-b", Message: "XID 79", Health: apiv1.HealthStateTypeUnhealthy, Error: "xid_79"},
					{EntityID: "GPU-a", Message: "XID 79"},
				},
			}},
		},
		{
			Component: "accelerator-nvidia-dcgm-thermal",
			States:    apiv1.HealthStates{{Name: "thermal", Health: apiv1.HealthStateTypeHealthy, Time: at}},
		},
	}
}

func TestHealthRows(t *testing.T) {
	rows := healthRows(healthFixture())
	require.Len(t, rows, 3, "the cpu component isn't a GPU component")

	assert.Equal(t, "accelerator-nvidia-dcgm-thermal", rows[0][colHealthComponent])
	assert.Equal(t, "Healthy", rows[0][colHealthHealth])
	assert.Equal(t, "", rows[0][colHealthEntityID])
	assert.Equal(t, "1800000000", rows[0][colHealthTime])

	assert.Equal(t, "GPU-a", rows[1][colHealthEntityID], "incidents are sorted by entity")
	assert.Equal(t, "Unhealthy", rows[1][colHealthHealth], "an incident without health keeps the state's")
	assert.Equal(t, "XID 79 detected", rows[1][colHealthReason])

	assert.Equal(t, "GPU-b", rows[2][colHealthEntityID])
	assert.Equal(t, "xid_79", rows[2][colHealthError])

	for _, row := range rows {
		assert.Len(t, row, len(healthColumns()))
	}
}

func TestHealthRowsIsStableAcrossRepeatedConversions(t *testing.T) {
	first := healthRows(healthFixture())
	for i := 0; i < 50; i++ {
		require.Equal(t, first, healthRows(healthFixture()))
	}
}

func TestHealthRowsWithoutTime(t *testing.T) {
	rows := healthRows([]ComponentHealth{{
		Component: "accelerator-nvidia-nccl",
		States:    apiv1.HealthStates{{Name: "nccl", Health: apiv1.HealthStateTypeHealthy}},
	}})
	require.Len(t, rows, 1)
	assert.Equal(t, "", rows[0][colHealthTime])
}
