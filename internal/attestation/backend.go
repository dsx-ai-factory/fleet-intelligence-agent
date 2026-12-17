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

package attestation

import (
	"context"
	"fmt"
	"time"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendauth"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
)

func toAttestationRequest(r *Result) *backendclient.AttestationRequest {
	if r == nil {
		return nil
	}
	req := &backendclient.AttestationRequest{
		AttestationData: backendclient.AttestationData{
			NonceRefreshTimestamp: r.NonceRefreshTimestamp,
			Success:               r.Success,
			ErrorMessage:          r.ErrorMessage,
			SDKResponse: backendclient.AttestationSDKResponse{
				ResultCode:    r.SDKResponse.ResultCode,
				ResultMessage: r.SDKResponse.ResultMessage,
			},
		},
	}

	if len(r.SDKResponse.Evidences) > 0 {
		req.AttestationData.SDKResponse.Evidences = make([]backendclient.EvidenceItem, 0, len(r.SDKResponse.Evidences))
		for _, ev := range r.SDKResponse.Evidences {
			req.AttestationData.SDKResponse.Evidences = append(req.AttestationData.SDKResponse.Evidences, backendclient.EvidenceItem{
				Arch:          ev.Arch,
				Certificate:   ev.Certificate,
				DriverVersion: ev.DriverVersion,
				Evidence:      ev.Evidence,
				Nonce:         ev.Nonce,
				VBIOSVersion:  ev.VBIOSVersion,
				Version:       ev.Version,
			})
		}
	}

	return req
}

type stateNonceProvider struct{ auth *backendauth.Manager }

func NewStateNonceProvider(auth *backendauth.Manager) NonceProvider {
	return &stateNonceProvider{auth: auth}
}

func (p *stateNonceProvider) GetNonce(ctx context.Context, agentUUID, _ string) (string, time.Time, error) {
	var nonce string
	var ts time.Time
	err := p.auth.Request(ctx, func(ctx context.Context, client backendclient.Client, jwt string) error {
		var requestErr error
		nonce, ts, requestErr = NewBackendNonceProvider(client).GetNonce(ctx, agentUUID, jwt)
		return requestErr
	})
	return nonce, ts, err
}

type stateSubmitter struct {
	state agentstate.State
	auth  *backendauth.Manager
}

// NewStateBackendSubmitter creates a submitter that resolves backend state dynamically.
func NewStateBackendSubmitter(state agentstate.State, auth *backendauth.Manager) Submitter {
	return &stateSubmitter{state: state, auth: auth}
}

func (s *stateSubmitter) Submit(ctx context.Context, result *Result, _ string) error {
	if result == nil {
		return fmt.Errorf("attestation submission requires result")
	}
	if result.AgentUUID == "" {
		if s.state == nil {
			return fmt.Errorf("%w: agent UUID not available in agent state", ErrNotEnrolled)
		}
		agentUUID, ok, err := s.state.GetAgentUUID(ctx)
		if err != nil {
			return err
		}
		if !ok || agentUUID == "" {
			return fmt.Errorf("%w: agent UUID not available in agent state", ErrNotEnrolled)
		}
		cloned := *result
		cloned.AgentUUID = agentUUID
		result = &cloned
	}
	return s.auth.Request(ctx, func(ctx context.Context, client backendclient.Client, jwt string) error {
		return NewBackendSubmitter(client).Submit(ctx, result, jwt)
	})
}
