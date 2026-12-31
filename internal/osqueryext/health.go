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
	"sort"
	"strconv"
	"strings"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
)

// gpuComponentPrefix selects the GPU components among fleetint's health components.
const gpuComponentPrefix = "accelerator-nvidia-"

// ComponentHealth is one fleetint component's latest health states.
type ComponentHealth struct {
	Component string
	States    apiv1.HealthStates
}

// healthRows turns the GPU components' latest health states into table rows: one
// row per state, or one per incident when the state lists per-device incidents.
// Rows are sorted by component, state, entity and message.
func healthRows(components []ComponentHealth) []map[string]string {
	var rows []map[string]string
	for _, c := range components {
		if !strings.HasPrefix(c.Component, gpuComponentPrefix) {
			continue
		}
		for _, state := range c.States {
			base := map[string]string{
				colHealthComponent: c.Component,
				colHealthState:     state.Name,
				colHealthHealth:    string(state.Health),
				colHealthReason:    state.Reason,
				colHealthError:     state.Error,
				colHealthEntityID:  "",
				colHealthMessage:   "",
				colHealthTime:      "",
			}
			if !state.Time.IsZero() {
				base[colHealthTime] = strconv.FormatInt(state.Time.Unix(), 10)
			}
			if len(state.Incidents) == 0 {
				rows = append(rows, base)
				continue
			}
			for _, incident := range state.Incidents {
				row := make(map[string]string, len(base))
				for k, v := range base {
					row[k] = v
				}
				row[colHealthEntityID] = incident.EntityID
				row[colHealthMessage] = incident.Message
				if incident.Health != "" {
					row[colHealthHealth] = string(incident.Health)
				}
				if incident.Error != "" {
					row[colHealthError] = incident.Error
				}
				rows = append(rows, row)
			}
		}
	}

	sort.SliceStable(rows, func(i, j int) bool {
		for _, column := range []string{colHealthComponent, colHealthState, colHealthEntityID, colHealthMessage} {
			if rows[i][column] != rows[j][column] {
				return rows[i][column] < rows[j][column]
			}
		}
		return false
	})
	return rows
}
