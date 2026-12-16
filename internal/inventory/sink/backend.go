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

// Package sink contains inventory sink implementations.
package sink

import (
	"context"
	"fmt"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendauth"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/inventory"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/inventory/mapper"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/validation/outbound"
)

type backendSink struct {
	state         agentstate.State
	clientFactory func(rawBaseURL string) (backendclient.Client, error)
}

// NewBackendSink creates the backend inventory sink.
func NewBackendSink(state agentstate.State) inventory.Sink {
	return &backendSink{
		state:         state,
		clientFactory: backendclient.New,
	}
}

func (s *backendSink) Export(ctx context.Context, snap *inventory.Snapshot) error {
	if s.state == nil {
		return fmt.Errorf("inventory backend export requires agent state")
	}
	if s.clientFactory == nil {
		return fmt.Errorf("inventory backend export requires backend client factory")
	}
	if snap == nil {
		return fmt.Errorf("inventory backend export requires inventory snapshot")
	}
	baseURL, ok, err := s.state.GetBackendBaseURL(ctx)
	if err != nil {
		return err
	}
	if !ok || baseURL == "" {
		log.Logger.Infow("inventory export skipped: agent not enrolled (no backend URL)")
		return inventory.ErrNotReady
	}
	jwt, ok, err := s.state.GetJWT(ctx)
	if err != nil {
		return err
	}
	if !ok || jwt == "" {
		log.Logger.Infow("inventory export skipped: agent not enrolled (no JWT)")
		return inventory.ErrNotReady
	}
	agentUUID, ok, err := s.state.GetAgentUUID(ctx)
	if err != nil {
		return err
	}
	if !ok || agentUUID == "" {
		log.Logger.Infow("inventory export skipped: agent not enrolled (no agent UUID)")
		return inventory.ErrNotReady
	}
	client, err := s.clientFactory(baseURL)
	if err != nil {
		return fmt.Errorf("create backend client: %w", err)
	}
	req := mapper.ToNodeUpsertRequest(snap)
	nodeGroup, nodeGroupOK, computeZone, computeZoneOK, err := s.state.GetNodePlacement(ctx)
	placementRead := err == nil
	if err != nil {
		log.Logger.Warnw("inventory export continuing without node placement metadata", "error", err)
	} else {
		if nodeGroupOK {
			req.NodeGroup = nodeGroup
		}
		if computeZoneOK {
			req.ComputeZone = computeZone
		}
	}
	enrollmentTime, ok, err := s.state.GetEnrollmentTime(ctx)
	if err != nil {
		log.Logger.Warnw("inventory export continuing without enrollment time", "error", err)
	} else if ok && !enrollmentTime.IsZero() {
		normalized := enrollmentTime.UTC()
		req.EnrolledAt = &normalized
	}
	outbound.LogIssues("inventory-backend-sink", "NodeUpsertRequest", outbound.ValidateNodeUpsertRequest(req), "agent_uuid", agentUUID)

	ctx = backendauth.WithJWTRefresh(ctx, s.state)
	var resp *backendclient.NodeUpsertResponse
	_, err = backendauth.Retry(ctx, s.state, client, jwt, func(token string) error {
		var requestErr error
		resp, requestErr = client.UpsertNode(ctx, agentUUID, req, token)
		return requestErr
	})
	if err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("inventory backend returned a nil node upsert response")
	}
	if placementRead && (resp.NodeGroup != nodeGroup || resp.ComputeZone != computeZone) {
		if err := s.state.SetNodePlacement(ctx, resp.NodeGroup, resp.ComputeZone); err != nil {
			return fmt.Errorf("persist backend-resolved node placement: %w", err)
		}
	}
	log.Logger.Infow("inventory exported to backend",
		"agent_uuid", agentUUID,
		"node_group", resp.NodeGroup,
		"compute_zone", resp.ComputeZone)
	return nil
}
