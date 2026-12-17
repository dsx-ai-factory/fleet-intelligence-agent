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

var newBackendClient = backendclient.New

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

type stateBackendClientFactory struct {
	state agentstate.State
}

func (f *stateBackendClientFactory) client(ctx context.Context) (backendclient.Client, error) {
	if f.state == nil {
		return nil, fmt.Errorf("backend client factory requires agent state")
	}
	baseURL, ok, err := f.state.GetBackendBaseURL(ctx)
	if err != nil {
		return nil, err
	}
	if !ok || baseURL == "" {
		return nil, fmt.Errorf("%w: backend base URL not available in agent state", ErrNotEnrolled)
	}
	return newBackendClient(baseURL)
}

type stateNonceProvider struct {
	factory *stateBackendClientFactory
}

// NewStateNonceProvider creates a nonce provider that resolves backend state dynamically.
func NewStateNonceProvider(state agentstate.State) NonceProvider {
	return &stateNonceProvider{factory: &stateBackendClientFactory{state: state}}
}

func (p *stateNonceProvider) GetNonce(ctx context.Context, agentUUID, jwt string) (string, time.Time, string, error) {
	client, err := p.factory.client(ctx)
	if err != nil {
		return "", time.Time{}, "", err
	}
	ctx = backendauth.WithJWTRefresh(ctx, p.factory.state)
	var nonce, responseJWT string
	var ts time.Time
	usedJWT, err := backendauth.Retry(ctx, p.factory.state, client, jwt, func(token string) error {
		var requestErr error
		nonce, ts, responseJWT, requestErr = NewBackendNonceProvider(client).GetNonce(ctx, agentUUID, token)
		return requestErr
	})
	if err != nil {
		return "", time.Time{}, "", err
	}
	// Header refreshes are already persisted by the callback. Return that
	// accepted token rather than the JWT used for the request, otherwise the
	// manager can overwrite it with the older enrollment/shared JWT. A token
	// updated by another workflow also takes precedence over this response.
	currentJWT, ok, err := p.factory.state.GetJWT(ctx)
	if err != nil {
		return "", time.Time{}, "", err
	}
	if ok && currentJWT != "" && currentJWT != usedJWT {
		responseJWT = currentJWT
	} else if responseJWT == "" && usedJWT != jwt {
		responseJWT = usedJWT
	}
	return nonce, ts, responseJWT, nil
}

type stateSubmitter struct {
	factory *stateBackendClientFactory
}

// NewStateBackendSubmitter creates a submitter that resolves backend state dynamically.
func NewStateBackendSubmitter(state agentstate.State) Submitter {
	return &stateSubmitter{factory: &stateBackendClientFactory{state: state}}
}

func (s *stateSubmitter) Submit(ctx context.Context, result *Result, jwt string) error {
	if result == nil {
		return fmt.Errorf("attestation submission requires result")
	}
	if result.AgentUUID == "" {
		if s.factory == nil || s.factory.state == nil {
			return fmt.Errorf("%w: agent UUID not available in agent state", ErrNotEnrolled)
		}
		agentUUID, ok, err := s.factory.state.GetAgentUUID(ctx)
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
	client, err := s.factory.client(ctx)
	if err != nil {
		return err
	}
	ctx = backendauth.WithJWTRefresh(ctx, s.factory.state)
	_, err = backendauth.Retry(ctx, s.factory.state, client, jwt, func(token string) error {
		return NewBackendSubmitter(client).Submit(ctx, result, token)
	})
	return err
}
