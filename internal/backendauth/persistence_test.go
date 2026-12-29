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
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pkgmetadata "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metadata"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
)

func persistentTestState(t *testing.T, path string) agentstate.State {
	t.Helper()
	db, err := sqlite.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, pkgmetadata.CreateTableMetadata(context.Background(), db))
	return agentstate.NewSQLiteWithDB(db, db)
}

func TestPersistedJWTRefreshSurvivesRestart(t *testing.T) {
	for _, carrier := range []string{"API header", "nonce body", "telemetry header"} {
		t.Run(carrier, func(t *testing.T) {
			ctx := context.Background()
			token := "saved"
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.NotEqual(t, "/v1/agent/enroll", r.URL.Path, "a restart must not require the revoked SAK")
				assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
				if carrier != "nonce body" {
					w.Header().Set("jwt_assertion", "refreshed")
				}
				_, _ = io.WriteString(w, `{"nonce":"nonce","jwtAssertion":"refreshed"}`)
			}))
			defer server.Close()
			base, err := url.Parse(server.URL)
			require.NoError(t, err)
			path := filepath.Join(t.TempDir(), "agent.state")
			state := persistentTestState(t, path)
			require.NoError(t, state.SetBackendBaseURL(ctx, server.URL))
			require.NoError(t, state.SetSAK(ctx, "revoked-sak"))
			enrollment, err := state.GetEnrollment(ctx)
			require.NoError(t, err)
			require.NoError(t, state.SaveJWT(ctx, enrollment, "saved"))
			factory := func(string) (backendclient.Client, error) {
				return backendclient.NewWithHTTPClient(base, server.Client()), nil
			}
			manager := NewWithState(state, factory)
			if carrier == "telemetry header" {
				res, err := manager.HTTPClient(server.Client()).Post(server.URL+"/v1/metrics", "application/json", strings.NewReader("{}"))
				require.NoError(t, err)
				require.NoError(t, res.Body.Close())
			} else {
				require.NoError(t, manager.Request(ctx, func(ctx context.Context, client backendclient.Client, jwt string) error {
					_, err := client.GetNonce(ctx, "node", jwt)
					return err
				}))
			}
			// Open a new database handle and manager, as a new process would.
			restarted := NewWithState(persistentTestState(t, path), factory)
			jwt, err := restarted.GetJWT(ctx)
			require.NoError(t, err)
			require.Equal(t, "refreshed", jwt)
			token = "refreshed"
			require.NoError(t, restarted.Request(ctx, func(ctx context.Context, client backendclient.Client, jwt string) error {
				_, err := client.GetNonce(ctx, "node", jwt)
				return err
			}))
		})
	}
}

func TestMissingOrRejectedJWTRecoveryPersists(t *testing.T) {
	for _, initial := range []string{"", "expired"} {
		for _, revoked := range []bool{false, true} {
			t.Run(initial+"/revoked="+fmt.Sprint(revoked), func(t *testing.T) {
				ctx := context.Background()
				path := filepath.Join(t.TempDir(), "agent.state")
				state := persistentTestState(t, path)
				require.NoError(t, state.SetBackendBaseURL(ctx, "https://backend.example.com"))
				require.NoError(t, state.SetSAK(ctx, "sak"))
				enrollment, err := state.GetEnrollment(ctx)
				require.NoError(t, err)
				require.NoError(t, state.SaveJWT(ctx, enrollment, initial))
				enrolls := 0
				denied := &backendclient.HTTPStatusError{StatusCode: http.StatusUnauthorized}
				factory := func(string) (backendclient.Client, error) {
					return &testClient{enroll: func(context.Context, string) (string, error) {
						enrolls++
						if revoked {
							return "", denied
						}
						return "recovered", nil
					}}, nil
				}
				manager := NewWithState(state, factory)
				err = manager.Request(ctx, func(_ context.Context, _ backendclient.Client, jwt string) error {
					if jwt == "expired" {
						return denied
					}
					assert.Equal(t, "recovered", jwt)
					return nil
				})
				require.Equal(t, 1, enrolls)
				if revoked {
					require.ErrorIs(t, err, denied)
					saved, err := state.GetEnrollment(ctx)
					require.NoError(t, err)
					require.Equal(t, initial, saved.JWT)
				} else {
					require.NoError(t, err)
					jwt, err := NewWithState(persistentTestState(t, path), factory).GetJWT(ctx)
					require.NoError(t, err)
					require.Equal(t, "recovered", jwt)
					require.Equal(t, 1, enrolls)
				}
			})
		}
	}
}

func TestLateRefreshCannotOverwriteNewEnrollmentJWT(t *testing.T) {
	ctx := context.Background()
	state := persistentTestState(t, filepath.Join(t.TempDir(), "agent.state"))
	require.NoError(t, state.SetBackendBaseURL(ctx, "https://backend.example.com"))
	require.NoError(t, state.SetSAK(ctx, "sak"))
	manager := NewWithState(state)
	require.NoError(t, manager.Seed(ctx, "old"))
	old, err := manager.getSession(ctx)
	require.NoError(t, err)
	// Re-enroll with the same SAK and endpoint but a new revision and JWT.
	require.NoError(t, state.SetEnrollmentTime(ctx, time.Now().UTC()))
	next, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.NoError(t, state.SaveJWT(ctx, next, "new-enrollment"))
	manager.observe(ctx, old, "old", "late-refresh")
	jwt, err := NewWithState(state).GetJWT(ctx)
	require.NoError(t, err)
	require.Equal(t, "new-enrollment", jwt)
}

type failingJWTStore struct{}

func (failingJWTStore) SaveJWT(context.Context, agentstate.Enrollment, string) error {
	return errors.New("database unavailable")
}

func TestPersistenceFailureKeepsUsableJWTInMemory(t *testing.T) {
	manager := testManager(nil)
	manager.store = failingJWTStore{}
	require.NoError(t, manager.Seed(context.Background(), "usable"))
	jwt, err := manager.GetJWT(context.Background())
	require.NoError(t, err)
	require.Equal(t, "usable", jwt)
}

func TestChangedEnrollmentNeverReusesSavedJWT(t *testing.T) {
	for _, field := range []string{"endpoint", "SAK"} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%v", field, restart), func(t *testing.T) {
				ctx := context.Background()
				enrolls := 0
				expectedSAK := "sak"
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/agent/enroll" {
						enrolls++
						assert.Equal(t, "Bearer "+expectedSAK, r.Header.Get("Authorization"))
						_, _ = io.WriteString(w, `{"jwtAssertion":"new-jwt"}`)
						return
					}
					assert.Equal(t, "Bearer new-jwt", r.Header.Get("Authorization"), "must never send the previous enrollment's JWT")
					_, _ = io.WriteString(w, `{"nonce":"nonce"}`)
				})
				first := httptest.NewServer(handler)
				defer first.Close()
				second := httptest.NewServer(handler)
				defer second.Close()
				path := filepath.Join(t.TempDir(), "agent.state")
				state := persistentTestState(t, path)
				require.NoError(t, state.SetBackendBaseURL(ctx, first.URL))
				require.NoError(t, state.SetSAK(ctx, "sak"))
				manager := NewWithState(state)
				require.NoError(t, manager.Seed(ctx, "old-jwt"))
				if field == "endpoint" {
					require.NoError(t, state.SetBackendBaseURL(ctx, second.URL))
				} else {
					expectedSAK = "new-sak"
					require.NoError(t, state.SetSAK(ctx, expectedSAK))
				}
				if restart {
					manager = NewWithState(persistentTestState(t, path))
				}
				require.NoError(t, manager.Request(ctx, func(ctx context.Context, client backendclient.Client, jwt string) error {
					_, err := client.GetNonce(ctx, "node", jwt)
					return err
				}))
				require.Equal(t, 1, enrolls)
			})
		}
	}
}

func TestRevertedEnrollmentDoesNotReviveOldJWT(t *testing.T) {
	ctx := context.Background()
	state := persistentTestState(t, filepath.Join(t.TempDir(), "agent.state"))
	require.NoError(t, state.SetBackendBaseURL(ctx, "https://backend.example.com"))
	require.NoError(t, state.SetSAK(ctx, "original-sak"))
	manager := NewWithState(state, func(string) (backendclient.Client, error) {
		return &testClient{enroll: func(context.Context, string) (string, error) { return "new-jwt", nil }}, nil
	})
	require.NoError(t, manager.Seed(ctx, "old-jwt"))
	old, err := manager.getSession(ctx)
	require.NoError(t, err)
	require.NoError(t, state.SetSAK(ctx, "temporary-sak"))
	require.NoError(t, state.SetSAK(ctx, "original-sak"))
	manager.observe(ctx, old, "old-jwt", "late-jwt")
	saved, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.Empty(t, saved.JWT)
	jwt, err := manager.GetJWT(ctx)
	require.NoError(t, err)
	require.Equal(t, "new-jwt", jwt)
}
