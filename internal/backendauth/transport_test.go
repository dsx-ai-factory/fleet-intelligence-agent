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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestTelemetryRecoveryRetainsJWTWhenReplayCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	enrolls := 0
	m := testManager(&testClient{enroll: func(context.Context, string) (string, error) { enrolls++; return "recovered", nil }})
	require.NoError(t, m.Seed(ctx, "old"))
	attempts := 0
	base := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		if attempts == 1 {
			return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}
		assert.Equal(t, "Bearer recovered", r.Header.Get("Authorization"))
		cancel()
		return nil, context.Canceled
	})}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://backend.example.com/v1/metrics", strings.NewReader("payload"))
	require.NoError(t, err)
	_, err = m.HTTPClient(base).Do(req)
	require.ErrorIs(t, err, context.Canceled)
	token, err := m.GetJWT(context.Background())
	require.NoError(t, err)
	require.Equal(t, "recovered", token)
	require.Equal(t, 1, enrolls)
}
func TestTelemetryRejectsDifferentOrigin(t *testing.T) {
	m := testManager(nil)
	require.NoError(t, m.Seed(context.Background(), "secret"))
	client := m.HTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("credentials sent to different origin")
		return nil, nil
	})})
	_, err := client.Get("https://other.example.com/v1/metrics")
	require.ErrorContains(t, err, "origin")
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
