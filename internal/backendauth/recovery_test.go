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

package backendauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
)

type testState struct {
	agentstate.State
	mu          sync.Mutex
	jwt         string
	getErr      error
	getErrAfter int
	reads       int
	setErr      error
}

func (s *testState) GetJWT(context.Context) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.reads > s.getErrAfter {
		return s.jwt, true, s.getErr
	}
	return s.jwt, true, nil
}
func (s *testState) SetJWT(_ context.Context, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return s.setErr
	}
	s.jwt = v
	return nil
}
func (*testState) GetSAK(context.Context) (string, bool, error) { return "sak", true, nil }

type testClient struct {
	backendclient.Client
	enrolls atomic.Int32
}

func (c *testClient) Enroll(context.Context, string) (string, error) {
	c.enrolls.Add(1)
	return "fresh", nil
}

func TestConcurrentBackendRecovery(t *testing.T) {
	state := &testState{jwt: "expired"}
	client := &testClient{}
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Retry(context.Background(), state, client, "expired", func(_ context.Context, token string) error {
				if token == "expired" {
					return &backendclient.HTTPStatusError{StatusCode: http.StatusUnauthorized}
				}
				if token != "fresh" {
					t.Errorf("unexpected token")
				}
				return nil
			})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, client.enrolls.Load())
}

// Each workflow must refresh without a metrics upload, including after recovery.
func TestWorkflowResponseRefresh(t *testing.T) {
	for _, operation := range []string{"inventory", "nonce", "attestation"} {
		for _, expired := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/expired=%t", operation, expired), func(t *testing.T) {
				state := &testState{jwt: "initial"}
				enrolls := 0
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/agent/enroll" {
						enrolls++
						assert.Equal(t, "Bearer sak", r.Header.Get("Authorization"))
						_, _ = w.Write([]byte(`{"jwtAssertion":"recovered"}`))
						return
					}
					if expired && r.Header.Get("Authorization") == "Bearer initial" {
						w.Header().Set("jwt_assertion", "must-ignore")
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					want := "initial"
					if expired {
						want = "recovered"
					}
					assert.Equal(t, "Bearer "+want, r.Header.Get("Authorization"))
					w.Header().Set("jwt_assertion", "fresh-header")
					_, _ = w.Write([]byte(`{"nodeGroup":"group","computeZone":"zone","nonce":"nonce"}`))
				}))
				defer server.Close()
				baseURL, err := url.Parse(server.URL)
				require.NoError(t, err)
				client := backendclient.NewWithHTTPClient(baseURL, server.Client())
				ctx := context.Background()
				_, err = Retry(ctx, state, client, "initial", func(ctx context.Context, jwt string) error {
					switch operation {
					case "inventory":
						_, err := client.UpsertNode(ctx, "node", &backendclient.NodeUpsertRequest{}, jwt)
						return err
					case "nonce":
						_, err := client.GetNonce(ctx, "node", jwt)
						return err
					default:
						return client.SubmitAttestation(ctx, "node", &backendclient.AttestationRequest{}, jwt)
					}
				})
				require.NoError(t, err)
				jwt, _, err := state.GetJWT(ctx)
				require.NoError(t, err)
				require.Equal(t, "fresh-header", jwt)
				if expired {
					require.Equal(t, 1, enrolls)
				} else {
					require.Zero(t, enrolls)
				}
			})
		}
	}
}

func TestLateResponseDoesNotOverwriteSharedJWT(t *testing.T) {
	state := &testState{jwt: "older"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("jwt_assertion", "late")
		_, _ = w.Write([]byte(`{"nodeGroup":"group","computeZone":"zone"}`))
	}))
	defer server.Close()
	baseURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	client := backendclient.NewWithHTTPClient(baseURL, server.Client())
	ctx := context.Background()
	_, err = Retry(ctx, state, client, "older", func(ctx context.Context, jwt string) error {
		// Another workflow updates state while this request is in flight.
		if err := state.SetJWT(ctx, "newer"); err != nil {
			return err
		}
		_, err := client.UpsertNode(ctx, "node", &backendclient.NodeUpsertRequest{}, jwt)
		return err
	})
	require.NoError(t, err)
	jwt, _, _ := state.GetJWT(ctx)
	require.Equal(t, "newer", jwt)
}

func TestWorkflowIgnoresRefreshHeaderOnFailure(t *testing.T) {
	for _, status := range []int{401, 403, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			state := &testState{jwt: "initial"}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("jwt_assertion", "invalid")
				w.WriteHeader(status)
			}))
			defer server.Close()
			baseURL, err := url.Parse(server.URL)
			require.NoError(t, err)
			client := backendclient.NewWithHTTPClient(baseURL, server.Client())
			ctx := context.Background()
			_, err = Retry(ctx, state, client, "initial", func(ctx context.Context, jwt string) error {
				return client.SubmitAttestation(ctx, "node", &backendclient.AttestationRequest{}, jwt)
			})
			require.Error(t, err)
			jwt, _, _ := state.GetJWT(ctx)
			require.Equal(t, "initial", jwt)
		})
	}
}

func TestJWTRefreshPropagatesStateErrors(t *testing.T) {
	for _, failure := range []string{"initial read", "header read", "header write"} {
		t.Run(failure, func(t *testing.T) {
			sentinel := errors.New("state unavailable")
			state := &testState{jwt: "initial"}
			if failure == "header write" {
				state.setErr = sentinel
			} else {
				state.getErr = sentinel
				if failure == "header read" {
					state.getErrAfter = 1
				}
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("jwt_assertion", "fresh")
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			baseURL, err := url.Parse(server.URL)
			require.NoError(t, err)
			client := backendclient.NewWithHTTPClient(baseURL, server.Client())
			_, err = Retry(context.Background(), state, client, "initial", func(ctx context.Context, jwt string) error {
				if failure == "initial read" {
					t.Error("request must not run when credential lookup fails")
				}
				return client.SubmitAttestation(ctx, "node", &backendclient.AttestationRequest{}, jwt)
			})
			require.ErrorIs(t, err, sentinel)
			require.Equal(t, "initial", state.jwt)
		})
	}
}

func TestLateNonceBodyDoesNotOverwriteSharedJWT(t *testing.T) {
	state := &testState{jwt: "older-request-jwt"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"nonce":"nonce","jwtAssertion":"late-body-jwt"}`))
	}))
	defer server.Close()
	baseURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	client := backendclient.NewWithHTTPClient(baseURL, server.Client())
	ctx := context.Background()
	_, err = Retry(ctx, state, client, "older-request-jwt", func(ctx context.Context, jwt string) error {
		if err := state.SetJWT(ctx, "newer-jwt"); err != nil {
			return err
		}
		_, err := client.GetNonce(ctx, "node", jwt)
		return err
	})
	require.NoError(t, err)
	jwt, _, err := state.GetJWT(ctx)
	require.NoError(t, err)
	require.Equal(t, "newer-jwt", jwt)
}
