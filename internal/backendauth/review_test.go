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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
)

func TestRecoveryUsesConcurrentRefreshAfterExchangeFailure(t *testing.T) {
	for _, outcome := range []string{"error", "empty", "canceled"} {
		t.Run(outcome, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			m := testManager(&testClient{enroll: func(context.Context, string) (string, error) {
				close(entered)
				<-release
				if outcome == "empty" {
					return "", nil
				}
				return "", errors.New("exchange failed")
			}})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			require.NoError(t, m.Seed(ctx, "A"))
			s, err := m.getSession(ctx)
			require.NoError(t, err)
			var calls atomic.Int32
			done := make(chan error, 1)
			go func() {
				done <- m.Request(ctx, func(_ context.Context, _ backendclient.Client, jwt string) error {
					calls.Add(1)
					if jwt == "A" {
						return &backendclient.HTTPStatusError{StatusCode: 401}
					}
					assert.Equal(t, "B", jwt)
					return nil
				})
			}()
			<-entered
			s.observe("A", "B")
			if outcome == "canceled" {
				cancel()
			}
			close(release)
			err = <-done
			if outcome == "canceled" {
				require.ErrorIs(t, err, context.Canceled)
				require.EqualValues(t, 1, calls.Load())
			} else {
				require.NoError(t, err)
				require.EqualValues(t, 2, calls.Load())
			}
			token, err := m.GetJWT(context.Background())
			require.NoError(t, err)
			require.Equal(t, "B", token)
		})
	}
}

func TestTelemetryEffectiveOrigins(t *testing.T) {
	for _, tc := range []struct {
		origin, target string
		allow          bool
	}{
		{"https://backend.example.com", "https://backend.example.com:443/v1/metrics", true},
		{"https://backend.example.com:443", "https://backend.example.com/v1/logs", true},
		{"http://localhost", "http://LOCALHOST:80/v1/logs", true},
		{"https://BACKEND.example.com", "https://backend.example.com/v1/metrics", true},
		{"https://[::1]", "https://[::1]:443/v1/metrics", true},
		{"https://backend.example.com", "https://backend.example.com:444/v1/metrics", false},
		{"https://backend.example.com", "http://backend.example.com:443/v1/metrics", false},
		{"https://backend.example.com", "https://other.example.com/v1/metrics", false},
	} {
		t.Run(tc.target, func(t *testing.T) {
			enrolls, sends := 0, 0
			m := New(func(context.Context) (agentstate.Enrollment, error) {
				return agentstate.Enrollment{BaseURL: tc.origin, SAK: "sak"}, nil
			}, func(string) (backendclient.Client, error) {
				return &testClient{enroll: func(context.Context, string) (string, error) { enrolls++; return "jwt", nil }}, nil
			})
			client := m.HTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				sends++
				assert.Equal(t, "Bearer jwt", r.Header.Get("Authorization"))
				return &http.Response{StatusCode: 204, Header: make(http.Header), Body: http.NoBody}, nil
			})})
			resp, err := client.Get(tc.target)
			if tc.allow {
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				require.Equal(t, 1, enrolls)
				require.Equal(t, 1, sends)
			} else {
				require.ErrorContains(t, err, "origin")
				require.Zero(t, enrolls)
				require.Zero(t, sends)
			}
		})
	}
}

type stalledResponseBody struct {
	closed chan struct{}
	once   sync.Once
	reads  atomic.Int32
}

func (b *stalledResponseBody) Read([]byte) (int, error) { b.reads.Add(1); <-b.closed; return 0, io.EOF }
func (b *stalledResponseBody) Close() error             { b.once.Do(func() { close(b.closed) }); return nil }
func TestTelemetryClosesRejectedBodyBeforeRecovery(t *testing.T) {
	rejected := &stalledResponseBody{closed: make(chan struct{})}
	defer func() { _ = rejected.Close() }()
	final := &stalledResponseBody{closed: make(chan struct{})}
	defer func() { _ = final.Close() }()
	m := testManager(&testClient{enroll: func(context.Context, string) (string, error) {
		select {
		case <-rejected.closed:
		default:
			t.Error("recovery started before rejected body was closed")
		}
		return "B", nil
	}})
	require.NoError(t, m.Seed(context.Background(), "A"))
	calls := 0
	client := m.HTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: 401, Body: rejected, Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: 401, Body: final, Header: make(http.Header)}, nil
	})})
	done := make(chan error, 1)
	go func() {
		resp, err := client.Post("https://backend.example.com/v1/metrics", "application/json", strings.NewReader("{}"))
		if err == nil {
			select {
			case <-final.closed:
				err = errors.New("terminal body closed before caller received it")
			default:
			}
			_ = resp.Body.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("401 body blocked recovery")
	}
	require.Zero(t, rejected.reads.Load())
	require.Equal(t, 2, calls)
}

func TestEnrollmentChangeDuringRecoveryPreventsReplay(t *testing.T) {
	for _, telemetry := range []bool{false, true} {
		t.Run(fmt.Sprintf("telemetry=%v", telemetry), func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var mu sync.Mutex
			enrollment := agentstate.Enrollment{BaseURL: "https://backend.example.com", SAK: "sak", Revision: "one"}
			m := New(func(context.Context) (agentstate.Enrollment, error) {
				mu.Lock()
				defer mu.Unlock()
				return enrollment, nil
			}, func(string) (backendclient.Client, error) {
				return &testClient{enroll: func(context.Context, string) (string, error) {
					close(entered)
					<-release
					return "recovered-old-session", nil
				}}, nil
			})
			require.NoError(t, m.Seed(context.Background(), "A"))
			var calls atomic.Int32
			done := make(chan error, 1)
			go func() {
				if telemetry {
					client := m.HTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
						calls.Add(1)
						return &http.Response{StatusCode: 401, Header: make(http.Header), Body: http.NoBody}, nil
					})})
					_, err := client.Post("https://backend.example.com/v1/metrics", "application/json", strings.NewReader("{}"))
					done <- err
				} else {
					done <- m.Request(context.Background(), func(context.Context, backendclient.Client, string) error {
						calls.Add(1)
						return &backendclient.HTTPStatusError{StatusCode: 401}
					})
				}
			}()
			<-entered
			mu.Lock()
			enrollment.Revision = "two"
			mu.Unlock()
			_, err := m.getSession(context.Background())
			close(release)
			require.NoError(t, err)
			require.ErrorIs(t, <-done, errEnrollmentChanged)
			require.EqualValues(t, 1, calls.Load())
		})
	}
}
