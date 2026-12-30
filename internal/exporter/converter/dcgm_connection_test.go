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

package converter

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/exporter/collector"
)

// TestOTLPConverterPreservesDCGMConnectionFailure verifies the existing backend
// contract carries an unavailable collection state without a new health enum.
func TestOTLPConverterPreservesDCGMConnectionFailure(t *testing.T) {
	const component = "accelerator-nvidia-dcgm-thermal"
	const reason = "DCGM unavailable; reconnecting"
	const nativeError = "Host engine connection invalid/disconnected"
	details := map[string]string{
		"dcgm_state":      "unavailable",
		"dcgm_error_code": "-21",
		"dcgm_error_name": "DCGM_ST_CONNECTION_NOT_VALID",
	}
	data := &collector.HealthData{
		Timestamp: time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC),
		MachineID: "test-machine",
		ComponentData: map[string]interface{}{
			component: map[string]interface{}{
				"component_name": component,
				"health":         "Degraded",
				"reason":         reason,
				"error":          nativeError,
				"extra_info":     details,
			},
		},
	}

	converted := NewOTLPConverter().Convert(data)
	require.NotNil(t, converted.Logs)
	require.Len(t, converted.Logs.ResourceLogs, 1)
	require.Len(t, converted.Logs.ResourceLogs[0].ScopeLogs, 1)
	records := converted.Logs.ResourceLogs[0].ScopeLogs[0].LogRecords
	require.Len(t, records, 1)
	attributes := records[0].Attributes
	assert.Equal(t, component, findAttribute(t, attributes, "component").GetStringValue())
	assert.Equal(t, "Degraded", findAttribute(t, attributes, "health").GetStringValue())
	assert.Equal(t, reason, findAttribute(t, attributes, "reason").GetStringValue())
	assert.Equal(t, nativeError, findAttribute(t, attributes, "error").GetStringValue())

	var exportedDetails map[string]string
	require.NoError(t, json.Unmarshal([]byte(findAttribute(t, attributes, "extra_info").GetStringValue()), &exportedDetails))
	assert.Equal(t, details, exportedDetails)
}
