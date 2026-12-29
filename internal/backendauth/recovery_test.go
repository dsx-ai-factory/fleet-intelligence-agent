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

type testClient struct {
	backendclient.Client
	enroll func(context.Context, string) (string, error)
}

func (c *testClient) Enroll(ctx context.Context, sak string) (string, error) {
	return c.enroll(ctx, sak)
}
func testManager(client backendclient.Client) *Manager {
	return New(func(context.Context) (agentstate.Enrollment, error) {
		return agentstate.Enrollment{BaseURL: "https://backend.example.com", SAK: "sak"}, nil
	}, func(string) (backendclient.Client, error) { return client, nil })
}
func TestConcurrentAcquisitionAndRecovery(t *testing.T) {
	for _, recover := range []bool{false, true} {
		t.Run(fmt.Sprint(recover), func(t *testing.T) {
			var enrolls atomic.Int32
			m := testManager(&testClient{enroll: func(context.Context, string) (string, error) { enrolls.Add(1); return "fresh", nil }})
			if recover {
				require.NoError(t, m.Seed(context.Background(), "expired"))
			}
			var wg sync.WaitGroup
			for range 32 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					err := m.Request(context.Background(), func(_ context.Context, _ backendclient.Client, jwt string) error {
						if jwt == "expired" {
							return &backendclient.HTTPStatusError{StatusCode: 401}
						}
						if jwt != "fresh" {
							return fmt.Errorf("unexpected JWT")
						}
						return nil
					})
					assert.NoError(t, err)
				}()
			}
			wg.Wait()
			require.EqualValues(t, 1, enrolls.Load())
		})
	}
}
func TestFailedEnrollmentCanRetry(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprint(empty), func(t *testing.T) {
			calls := 0
			m := testManager(&testClient{enroll: func(context.Context, string) (string, error) {
				calls++
				if calls == 1 {
					if empty {
						return "", nil
					}
					return "", errors.New("unavailable")
				}
				return "fresh", nil
			}})
			_, err := m.GetJWT(context.Background())
			require.Error(t, err)
			jwt, err := m.GetJWT(context.Background())
			require.NoError(t, err)
			require.Equal(t, "fresh", jwt)
		})
	}
}
func TestRequestRetriesOnlyOnceAndOnly401(t *testing.T) {
	for _, status := range []int{401, 403, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			enrolls := 0
			m := testManager(&testClient{enroll: func(context.Context, string) (string, error) { enrolls++; return "fresh", nil }})
			require.NoError(t, m.Seed(context.Background(), "old"))
			calls := 0
			err := m.Request(context.Background(), func(context.Context, backendclient.Client, string) error {
				calls++
				return &backendclient.HTTPStatusError{StatusCode: status}
			})
			require.Error(t, err)
			if status == 401 {
				require.Equal(t, 2, calls)
				require.Equal(t, 1, enrolls)
			} else {
				require.Equal(t, 1, calls)
				require.Zero(t, enrolls)
			}
		})
	}
}
func TestEnrollmentChangesIsolateInflightResponses(t *testing.T) {
	for _, field := range []string{"SAK", "endpoint", "revision", "unenroll"} {
		t.Run(field, func(t *testing.T) {
			enrollment := agentstate.Enrollment{BaseURL: "https://backend.example.com", SAK: "sak", Revision: "one"}
			enrolls := 0
			m := New(func(context.Context) (agentstate.Enrollment, error) { return enrollment, nil }, func(string) (backendclient.Client, error) {
				return &testClient{enroll: func(context.Context, string) (string, error) { enrolls++; return "new-session", nil }}, nil
			})
			require.NoError(t, m.Seed(context.Background(), "old-session"))
			old, err := m.getSession(context.Background())
			require.NoError(t, err)
			switch field {
			case "SAK":
				enrollment.SAK = "new-sak"
			case "endpoint":
				enrollment.BaseURL = "https://other.example.com"
			case "revision":
				enrollment.Revision = "two"
			case "unenroll":
				enrollment.SAK = ""
			}
			jwt, err := m.GetJWT(context.Background())
			if field == "unenroll" {
				require.ErrorIs(t, err, ErrNotEnrolled)
				require.Empty(t, jwt)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "new-session", jwt)
			m.observe(context.Background(), old, "old-session", "late-response")
			jwt, err = m.GetJWT(context.Background())
			require.NoError(t, err)
			require.Equal(t, "new-session", jwt)
			require.Equal(t, 1, enrolls)
		})
	}
}
func TestConcurrentRefreshKeepsFirstAcceptedResponse(t *testing.T) {
	m := testManager(nil)
	ctx := context.Background()
	require.NoError(t, m.Seed(ctx, "A"))
	s, err := m.getSession(ctx)
	require.NoError(t, err)
	var wg sync.WaitGroup
	for _, jwt := range []string{"B", "C"} {
		wg.Add(1)
		go func() { defer wg.Done(); m.observe(context.Background(), s, "A", jwt) }()
	}
	wg.Wait()
	token, err := m.GetJWT(ctx)
	require.NoError(t, err)
	require.Contains(t, []string{"B", "C"}, token)
	m.observe(context.Background(), s, "A", "late")
	require.Equal(t, token, s.currentJWT())
}
func TestRestartWithoutPersistedJWTAcquiresFromSAK(t *testing.T) {
	enrolls := 0
	client := &testClient{enroll: func(context.Context, string) (string, error) { enrolls++; return fmt.Sprintf("jwt-%d", enrolls), nil }}
	first, err := testManager(client).GetJWT(context.Background())
	require.NoError(t, err)
	second, err := testManager(client).GetJWT(context.Background())
	require.NoError(t, err)
	require.NotEqual(t, first, second)
}
func TestCanceledWaiterDoesNotDiscardSession(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	m := testManager(&testClient{enroll: func(context.Context, string) (string, error) { close(entered); <-release; return "fresh", nil }})
	done := make(chan error, 1)
	go func() { _, err := m.GetJWT(context.Background()); done <- err }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := m.GetJWT(ctx)
	require.ErrorIs(t, err, context.Canceled)
	close(release)
	require.NoError(t, <-done)
	jwt, err := m.GetJWT(context.Background())
	require.NoError(t, err)
	require.Equal(t, "fresh", jwt)
}
func TestManagerRejectsMissingEnrollment(t *testing.T) {
	m := New(func(context.Context) (agentstate.Enrollment, error) { return agentstate.Enrollment{}, nil })
	_, err := m.GetJWT(context.Background())
	require.ErrorIs(t, err, ErrNotEnrolled)
}
func TestAPIAndTelemetryShareResponseRefresh(t *testing.T) {
	var enrolls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/agent/enroll":
			enrolls.Add(1)
			assert.Equal(t, "Bearer sak", r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"jwtAssertion":"A"}`)
		case "/v1/metrics":
			assert.Equal(t, "Bearer A", r.Header.Get("Authorization"))
			w.Header().Set("jwt_assertion", "B")
			w.WriteHeader(204)
		case "/v1/agent/nodes/node/nonce":
			assert.Equal(t, "Bearer B", r.Header.Get("Authorization"))
			w.Header().Set("jwt_assertion", "C")
			_, _ = io.WriteString(w, `{"nonce":"nonce","jwtAssertion":"body-token"}`)
		case "/v1/logs":
			assert.Equal(t, "Bearer C", r.Header.Get("Authorization"))
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	base, err := url.Parse(server.URL)
	require.NoError(t, err)
	m := New(func(context.Context) (agentstate.Enrollment, error) {
		return agentstate.Enrollment{BaseURL: server.URL, SAK: "sak"}, nil
	}, func(string) (backendclient.Client, error) {
		return backendclient.NewWithHTTPClient(base, server.Client()), nil
	})
	client := m.HTTPClient(server.Client())
	res, err := client.Post(server.URL+"/v1/metrics", "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	require.NoError(t, m.Request(context.Background(), func(ctx context.Context, c backendclient.Client, jwt string) error {
		_, err := c.GetNonce(ctx, "node", jwt)
		return err
	}))
	res, err = client.Post(server.URL+"/v1/logs", "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	require.EqualValues(t, 1, enrolls.Load())
}

func TestCanceledEnrollmentSnapshotWaiter(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	m := New(func(context.Context) (agentstate.Enrollment, error) {
		close(entered)
		<-release
		return agentstate.Enrollment{}, nil
	})
	done := make(chan error, 1)
	go func() { _, err := m.GetJWT(context.Background()); done <- err }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := m.GetJWT(ctx)
	require.ErrorIs(t, err, context.Canceled)
	close(release)
	require.ErrorIs(t, <-done, ErrNotEnrolled)
}

func TestLateAPIAndTelemetryResponsesPreserveAcceptedRefresh(t *testing.T) {
	for _, lateAPI := range []bool{false, true} {
		t.Run(fmt.Sprintf("late API=%v", lateAPI), func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				isAPI := strings.HasSuffix(r.URL.Path, "/nonce")
				assert.Equal(t, "Bearer A", r.Header.Get("Authorization"))
				if isAPI == lateAPI {
					close(entered)
					<-release
					w.Header().Set("jwt_assertion", "late")
				} else {
					w.Header().Set("jwt_assertion", "winner")
				}
				if isAPI {
					_, _ = io.WriteString(w, `{"nonce":"nonce"}`)
				} else {
					w.WriteHeader(204)
				}
			}))
			defer server.Close()
			base, err := url.Parse(server.URL)
			require.NoError(t, err)
			m := New(func(context.Context) (agentstate.Enrollment, error) {
				return agentstate.Enrollment{BaseURL: server.URL, SAK: "sak"}, nil
			}, func(string) (backendclient.Client, error) {
				return backendclient.NewWithHTTPClient(base, server.Client()), nil
			})
			require.NoError(t, m.Seed(context.Background(), "A"))
			api := func() error {
				return m.Request(context.Background(), func(ctx context.Context, c backendclient.Client, jwt string) error {
					_, err := c.GetNonce(ctx, "node", jwt)
					return err
				})
			}
			telemetry := func() error {
				res, err := m.HTTPClient(server.Client()).Post(server.URL+"/v1/metrics", "application/json", strings.NewReader("{}"))
				if err != nil {
					return err
				}
				return res.Body.Close()
			}
			late, first := telemetry, api
			if lateAPI {
				late, first = api, telemetry
			}
			done := make(chan error, 1)
			go func() { done <- late() }()
			<-entered
			firstErr := first()
			close(release)
			require.NoError(t, firstErr)
			require.NoError(t, <-done)
			token, err := m.GetJWT(context.Background())
			require.NoError(t, err)
			require.Equal(t, "winner", token)
		})
	}
}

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
			m.observe(context.Background(), s, "A", "B")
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
			require.ErrorIs(t, <-done, ErrEnrollmentChanged)
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestEnrollmentChangeBefore401PreventsReplay(t *testing.T) {
	for _, change := range []string{"endpoint", "SAK", "revision"} {
		t.Run(change, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var mu sync.Mutex
			enrollment := agentstate.Enrollment{BaseURL: "https://backend-a.example.com", SAK: "sak-a", Revision: "one"}
			var enrolls, calls atomic.Int32
			m := New(func(context.Context) (agentstate.Enrollment, error) {
				mu.Lock()
				defer mu.Unlock()
				return enrollment, nil
			}, func(string) (backendclient.Client, error) {
				return &testClient{enroll: func(context.Context, string) (string, error) { enrolls.Add(1); return "B", nil }}, nil
			})
			require.NoError(t, m.Seed(context.Background(), "A"))
			done := make(chan error, 1)
			go func() {
				done <- m.Request(context.Background(), func(_ context.Context, _ backendclient.Client, jwt string) error {
					calls.Add(1)
					assert.Equal(t, "A", jwt)
					if calls.Load() == 1 {
						close(entered)
						<-release
					}
					return &backendclient.HTTPStatusError{StatusCode: 401}
				})
			}()
			<-entered
			mu.Lock()
			switch change {
			case "endpoint":
				enrollment.BaseURL = "https://backend-b.example.com"
			case "SAK":
				enrollment.SAK = "sak-b"
			case "revision":
				enrollment.Revision = "two"
			}
			mu.Unlock()
			close(release)
			require.ErrorIs(t, <-done, ErrEnrollmentChanged)
			require.EqualValues(t, 1, calls.Load())
			require.Zero(t, enrolls.Load())
			// A later workflow may acquire credentials for the new enrollment, but the
			// original callback and its already-prepared payload must never be replayed.
			require.NoError(t, m.Request(context.Background(), func(_ context.Context, _ backendclient.Client, jwt string) error {
				assert.Equal(t, "B", jwt)
				return nil
			}))
			require.EqualValues(t, 1, enrolls.Load())
		})
	}
}

func waitForExchangeWaiters(t *testing.T, s *session, want int) {
	t.Helper()
	require.Eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.exchange != nil && s.exchange.waiters == want }, 2*time.Second, time.Millisecond)
}

func TestConcurrentCallersShareFailedExchange(t *testing.T) {
	for _, recovery := range []bool{false, true} {
		for _, empty := range []bool{false, true} {
			t.Run(fmt.Sprintf("recovery=%v/empty=%v", recovery, empty), func(t *testing.T) {
				entered, release := make(chan struct{}), make(chan struct{})
				defer close(release)
				exchangeErr := errors.New("backend unavailable")
				var enrolls atomic.Int32
				m := testManager(&testClient{enroll: func(context.Context, string) (string, error) {
					if enrolls.Add(1) == 1 {
						close(entered)
						<-release
						if empty {
							return "", nil
						}
						return "", exchangeErr
					}
					return "fresh", nil
				}})
				if recovery {
					require.NoError(t, m.Seed(context.Background(), "expired"))
				}
				s, err := m.getSession(context.Background())
				require.NoError(t, err)
				request := func(ctx context.Context) error {
					return m.Request(ctx, func(_ context.Context, _ backendclient.Client, jwt string) error {
						if jwt == "expired" {
							return &backendclient.HTTPStatusError{StatusCode: 401}
						}
						assert.Equal(t, "fresh", jwt)
						return nil
					})
				}
				const n = 8
				results := make(chan error, n)
				for range n {
					go func() { results <- request(context.Background()) }()
				}
				<-entered
				waitForExchangeWaiters(t, s, n)
				// An explicit send lets cleanup close the channel if synchronization fails.
				release <- struct{}{}
				for range n {
					err := <-results
					if empty {
						require.ErrorContains(t, err, "empty JWT")
					} else {
						require.ErrorIs(t, err, exchangeErr)
					}
				}
				require.EqualValues(t, 1, enrolls.Load())
				require.NoError(t, request(context.Background()))
				require.EqualValues(t, 2, enrolls.Load())
			})
		}
	}
}

func TestCancelingExchangeInitiatorDoesNotCancelWaiter(t *testing.T) {
	entered, release, exchangeCanceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(release)
	var enrolls atomic.Int32
	m := testManager(&testClient{enroll: func(ctx context.Context, _ string) (string, error) {
		enrolls.Add(1)
		close(entered)
		select {
		case <-ctx.Done():
			close(exchangeCanceled)
			return "", ctx.Err()
		case <-release:
			return "fresh", nil
		}
	}})
	s, err := m.getSession(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := m.GetJWT(ctx); first <- err }()
	<-entered
	go func() {
		jwt, err := m.GetJWT(context.Background())
		if err == nil && jwt != "fresh" {
			err = fmt.Errorf("unexpected JWT")
		}
		second <- err
	}()
	waitForExchangeWaiters(t, s, 2)
	cancel()
	require.ErrorIs(t, <-first, context.Canceled)
	waitForExchangeWaiters(t, s, 1)
	select {
	case <-exchangeCanceled:
		t.Fatal("one canceled caller canceled another's exchange")
	default:
	}
	release <- struct{}{}
	require.NoError(t, <-second)
	require.EqualValues(t, 1, enrolls.Load())
}

func TestExchangeCanceledWhenAllCallersLeave(t *testing.T) {
	entered, exchangeCanceled := make(chan struct{}), make(chan struct{})
	var enrolls atomic.Int32
	m := testManager(&testClient{enroll: func(ctx context.Context, _ string) (string, error) {
		if enrolls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			close(exchangeCanceled)
			return "", ctx.Err()
		}
		return "fresh", nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := m.GetJWT(ctx); done <- err }()
	<-entered
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	select {
	case <-exchangeCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("unneeded exchange was not canceled")
	}
	jwt, err := m.GetJWT(context.Background())
	require.NoError(t, err)
	require.Equal(t, "fresh", jwt)
	require.EqualValues(t, 2, enrolls.Load())
}
