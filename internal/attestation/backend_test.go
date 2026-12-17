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
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
)

type stubState struct {
	baseURL   string
	baseOK    bool
	baseErr   error
	jwt       string
	jwtOK     bool
	jwtErr    error
	setJWT    string
	sak       string
	agentUUID string
	agentOK   bool
	agentErr  error
}

func (s *stubState) GetBackendBaseURL(context.Context) (string, bool, error) {
	return s.baseURL, s.baseOK, s.baseErr
}
func (s *stubState) SetBackendBaseURL(context.Context, string) error { return nil }
func (s *stubState) GetJWT(context.Context) (string, bool, error)    { return s.jwt, s.jwtOK, s.jwtErr }
func (s *stubState) SetJWT(_ context.Context, v string) error        { s.setJWT = v; s.jwt = v; return nil }
func (s *stubState) GetSAK(context.Context) (string, bool, error)    { return s.sak, s.sak != "", nil }
func (s *stubState) SetSAK(context.Context, string) error            { return nil }
func (s *stubState) GetAgentUUID(context.Context) (string, bool, error) {
	return s.agentUUID, s.agentOK, s.agentErr
}
func (s *stubState) SetAgentUUID(context.Context, string) error { return nil }
func (s *stubState) GetOrCreateAgentUUID(_ context.Context, create func() (string, error)) (string, bool, error) {
	if s.agentErr != nil {
		return "", false, s.agentErr
	}
	if s.agentOK && s.agentUUID != "" {
		return s.agentUUID, false, nil
	}
	value, err := create()
	if err != nil {
		return "", false, err
	}
	s.agentUUID = value
	s.agentOK = true
	return value, true, nil
}
func (s *stubState) GetNodeGroup(context.Context) (string, bool, error) {
	return "", false, nil
}
func (s *stubState) SetNodeGroup(context.Context, string) error { return nil }
func (s *stubState) GetComputeZone(context.Context) (string, bool, error) {
	return "", false, nil
}
func (s *stubState) SetComputeZone(context.Context, string) error { return nil }
func (s *stubState) GetNodePlacement(context.Context) (string, bool, string, bool, error) {
	return "", false, "", false, nil
}
func (s *stubState) SetNodePlacement(context.Context, string, string) error { return nil }
func (s *stubState) GetEnrollmentTime(context.Context) (time.Time, bool, error) {
	return time.Time{}, false, nil
}
func (s *stubState) SetEnrollmentTime(context.Context, time.Time) error { return nil }

type recordingClient struct {
	lastAgentUUID string
	lastJWT       string
	lastReq       *backendclient.AttestationRequest
	nonceResp     *backendclient.NonceResponse
	enrollFn      func(string) (string, error)
	nonceFn       func(string) (*backendclient.NonceResponse, error)
	submitFn      func(string) error
}

func (c *recordingClient) Enroll(_ context.Context, sak string) (string, error) {
	if c.enrollFn != nil {
		return c.enrollFn(sak)
	}
	return "", nil
}
func (c *recordingClient) UpsertNode(context.Context, string, *backendclient.NodeUpsertRequest, string) (*backendclient.NodeUpsertResponse, error) {
	return nil, nil
}
func (c *recordingClient) GetNonce(_ context.Context, _ string, jwt string) (*backendclient.NonceResponse, error) {
	if c.nonceFn != nil {
		return c.nonceFn(jwt)
	}
	return c.nonceResp, nil
}
func (c *recordingClient) SubmitAttestation(_ context.Context, agentUUID string, req *backendclient.AttestationRequest, jwt string) error {
	c.lastAgentUUID = agentUUID
	c.lastJWT = jwt
	c.lastReq = req
	if c.submitFn != nil {
		return c.submitFn(jwt)
	}
	return nil
}

func TestAttestationBackendRecoversJWTWithoutInventory(t *testing.T) {
	for _, operation := range []string{"nonce", "submit"} {
		t.Run(operation, func(t *testing.T) {
			original := newBackendClient
			t.Cleanup(func() { newBackendClient = original })
			state := &stubState{baseURL: "https://backend.example.com", baseOK: true, jwt: "expired", jwtOK: true, sak: "sak"}
			calls, enrolls := 0, 0
			client := &recordingClient{enrollFn: func(sak string) (string, error) {
				enrolls++
				require.Equal(t, "sak", sak)
				return "fresh", nil
			}}
			check := func(jwt string) error {
				calls++
				if calls == 1 {
					require.Equal(t, "expired", jwt)
					return &backendclient.HTTPStatusError{StatusCode: http.StatusUnauthorized}
				}
				require.Equal(t, "fresh", jwt)
				return nil
			}
			client.nonceFn = func(jwt string) (*backendclient.NonceResponse, error) {
				if err := check(jwt); err != nil {
					return nil, err
				}
				return &backendclient.NonceResponse{Nonce: "nonce"}, nil
			}
			client.submitFn = check
			newBackendClient = func(string) (backendclient.Client, error) { return client, nil }
			if operation == "nonce" {
				nonce, _, err := NewStateNonceProvider(state).GetNonce(context.Background(), "node-1", "expired")
				require.NoError(t, err)
				require.Equal(t, "nonce", nonce)
				require.Equal(t, "fresh", state.jwt)
			} else {
				require.NoError(t, NewStateBackendSubmitter(state).Submit(context.Background(), &Result{AgentUUID: "node-1"}, "expired"))
			}
			require.Equal(t, "fresh", state.jwt)
			require.Equal(t, 2, calls)
			require.Equal(t, 1, enrolls)
		})
	}
}

func TestToAttestationRequest(t *testing.T) {
	refreshTS := time.Now().UTC()
	req := toAttestationRequest(&Result{
		NonceRefreshTimestamp: refreshTS,
		Success:               true,
		ErrorMessage:          "",
		SDKResponse: SDKResponse{
			ResultCode:    7,
			ResultMessage: "ok",
			Evidences: []EvidenceItem{{
				Arch:          "BLACKWELL",
				Certificate:   "cert",
				DriverVersion: "575.1",
				Evidence:      "blob",
				Nonce:         "nonce",
				VBIOSVersion:  "vbios",
				Version:       "1.0",
			}},
		},
	})
	require.NotNil(t, req)
	require.Equal(t, refreshTS, req.AttestationData.NonceRefreshTimestamp)
	require.True(t, req.AttestationData.Success)
	require.Len(t, req.AttestationData.SDKResponse.Evidences, 1)
	require.Equal(t, "BLACKWELL", req.AttestationData.SDKResponse.Evidences[0].Arch)
	require.Nil(t, toAttestationRequest(nil))
}

func TestStateBackendClientFactory(t *testing.T) {
	orig := newBackendClient
	t.Cleanup(func() { newBackendClient = orig })

	client := &recordingClient{}
	newBackendClient = func(rawBaseURL string) (backendclient.Client, error) {
		require.Equal(t, "https://backend.example.com", rawBaseURL)
		return client, nil
	}

	factory := &stateBackendClientFactory{state: &stubState{baseURL: "https://backend.example.com", baseOK: true}}
	got, err := factory.client(context.Background())
	require.NoError(t, err)
	require.Equal(t, client, got)

	_, err = (&stateBackendClientFactory{}).client(context.Background())
	require.ErrorContains(t, err, "requires agent state")

	_, err = (&stateBackendClientFactory{state: &stubState{baseErr: errors.New("boom")}}).client(context.Background())
	require.ErrorContains(t, err, "boom")

	_, err = (&stateBackendClientFactory{state: &stubState{baseOK: false}}).client(context.Background())
	require.ErrorContains(t, err, "backend base URL not available")
}

func TestStateProvidersAndSubmitter(t *testing.T) {
	orig := newBackendClient
	t.Cleanup(func() { newBackendClient = orig })

	recording := &recordingClient{
		nonceResp: &backendclient.NonceResponse{
			Nonce:                 "abc123",
			NonceRefreshTimestamp: time.Unix(10, 0).UTC(),
			JWTAssertion:          "new-jwt",
		},
	}
	newBackendClient = func(rawBaseURL string) (backendclient.Client, error) {
		require.Equal(t, "https://backend.example.com", rawBaseURL)
		return recording, nil
	}

	state := &stubState{
		baseURL: "https://backend.example.com", baseOK: true,
		jwt: "jwt-token", jwtOK: true,
		agentUUID: "node-1", agentOK: true,
	}

	jwtProvider := NewStateJWTProvider(state)
	jwt, err := jwtProvider.GetJWT(context.Background())
	require.NoError(t, err)
	require.Equal(t, "jwt-token", jwt)
	require.NoError(t, state.SetJWT(context.Background(), "updated"))
	require.Equal(t, "updated", state.setJWT)

	agentUUID, err := NewStateAgentUUIDProvider(state)(context.Background())
	require.NoError(t, err)
	require.Equal(t, "node-1", agentUUID)

	nonce, ts, err := NewStateNonceProvider(state).GetNonce(context.Background(), "node-1", "jwt-token")
	require.NoError(t, err)
	require.Equal(t, "abc123", nonce)
	require.Equal(t, time.Unix(10, 0).UTC(), ts)

	result := &Result{
		AgentUUID: "node-1",
		SDKResponse: SDKResponse{
			ResultCode: 1,
			Evidences:  []EvidenceItem{{Arch: "BLACKWELL"}},
		},
	}
	err = NewStateBackendSubmitter(state).Submit(context.Background(), result, "jwt-token")
	require.NoError(t, err)
	require.Equal(t, "node-1", recording.lastAgentUUID)
	// Submission must use the shared token updated since the caller read it.
	require.Equal(t, "updated", recording.lastJWT)
	require.NotNil(t, recording.lastReq)
	require.Equal(t, "BLACKWELL", recording.lastReq.AttestationData.SDKResponse.Evidences[0].Arch)

	recording.lastAgentUUID = ""
	err = NewStateBackendSubmitter(state).Submit(context.Background(), &Result{}, "jwt-token")
	require.NoError(t, err)
	require.Equal(t, "node-1", recording.lastAgentUUID)
}

func TestStateBackendSubmitterMissingStateDoesNotPanic(t *testing.T) {
	err := NewStateBackendSubmitter(nil).Submit(context.Background(), &Result{}, "jwt-token")
	require.ErrorIs(t, err, ErrNotEnrolled)
	require.ErrorContains(t, err, "agent UUID not available")
}

func TestStateProvidersPropagateBackendClientConstructionErrors(t *testing.T) {
	orig := newBackendClient
	t.Cleanup(func() { newBackendClient = orig })

	newBackendClient = func(string) (backendclient.Client, error) {
		return nil, errors.New("construct failed")
	}
	state := &stubState{baseURL: "https://backend.example.com", baseOK: true}

	_, _, err := NewStateNonceProvider(state).GetNonce(context.Background(), "node-1", "jwt-token")
	require.ErrorContains(t, err, "construct failed")

	err = NewStateBackendSubmitter(state).Submit(context.Background(), &Result{AgentUUID: "node-1"}, "jwt-token")
	require.ErrorContains(t, err, "construct failed")
}

// Model a shared JWT update after the manager reads it but before nonce lookup.
type jwtProviderAfterRead struct {
	JWTProvider
	afterRead func()
}

func (p *jwtProviderAfterRead) GetJWT(ctx context.Context) (string, error) {
	jwt, err := p.JWTProvider.GetJWT(ctx)
	p.afterRead()
	return jwt, err
}

func TestManagerPreservesNonceRefresh(t *testing.T) {
	for _, tc := range []struct {
		name               string
		recover, shared    bool
		header, body, want string
	}{
		{name: "header", header: "header-jwt", want: "header-jwt"},
		{name: "re-enrollment and header", recover: true, header: "header-jwt", want: "header-jwt"},
		{name: "shared JWT and header", shared: true, header: "header-jwt", want: "header-jwt"},
		{name: "header takes precedence over body", recover: true, header: "header-jwt", body: "older-body-jwt", want: "header-jwt"},
		{name: "legacy body", body: "body-jwt", want: "body-jwt"},
		{name: "legacy body after recovery", recover: true, body: "body-jwt", want: "body-jwt"},
		{name: "legacy body after shared update", shared: true, body: "body-jwt", want: "body-jwt"},
		{name: "re-enrollment without header", recover: true, want: "recovered-jwt"},
		{name: "shared JWT without header", shared: true, want: "shared-jwt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var enrolls, nonces, submissions atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/agent/enroll":
					enrolls.Add(1)
					assert.Equal(t, "Bearer sak", r.Header.Get("Authorization"))
					_, _ = w.Write([]byte(`{"jwtAssertion":"recovered-jwt"}`))
				case "/v1/agent/nodes/node-1/nonce":
					nonces.Add(1)
					if tc.recover && r.Header.Get("Authorization") == "Bearer caller-jwt" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					expected := "caller-jwt"
					if tc.recover {
						expected = "recovered-jwt"
					}
					if tc.shared {
						expected = "shared-jwt"
					}
					assert.Equal(t, "Bearer "+expected, r.Header.Get("Authorization"))
					if tc.header != "" {
						w.Header().Set("jwt_assertion", tc.header)
					}
					_ = json.NewEncoder(w).Encode(backendclient.NonceResponse{
						Nonce: "nonce", NonceRefreshTimestamp: time.Unix(10, 0).UTC(), JWTAssertion: tc.body,
					})
				case "/v1/agent/nodes/node-1/attestation":
					submissions.Add(1)
					assert.Equal(t, "Bearer "+tc.want, r.Header.Get("Authorization"), "manager rolled back nonce refresh")
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			baseURL, err := url.Parse(server.URL)
			require.NoError(t, err)
			original := newBackendClient
			t.Cleanup(func() { newBackendClient = original })
			newBackendClient = func(string) (backendclient.Client, error) {
				return backendclient.NewWithHTTPClient(baseURL, server.Client()), nil
			}
			state := &stubState{baseURL: server.URL, baseOK: true, jwt: "caller-jwt", jwtOK: true, sak: "sak"}
			provider := &jwtProviderAfterRead{JWTProvider: NewStateJWTProvider(state), afterRead: func() {
				if tc.shared {
					require.NoError(t, state.SetJWT(context.Background(), "shared-jwt"))
				}
			}}
			manager := NewManager(
				func(context.Context) (string, error) { return "node-1", nil },
				provider, NewStateNonceProvider(state),
				&testEvidenceCollector{resp: &SDKResponse{ResultCode: 200}},
				NewStateBackendSubmitter(state), AttestationConfig{},
			)
			result, err := manager.CollectOnce(context.Background())
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, tc.want, state.jwt)
			require.EqualValues(t, 1, submissions.Load())
			if tc.recover {
				require.EqualValues(t, 1, enrolls.Load())
				require.EqualValues(t, 2, nonces.Load())
			} else {
				require.Zero(t, enrolls.Load())
				require.EqualValues(t, 1, nonces.Load())
			}
		})
	}
}
