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
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
)

type testState struct {
	agentstate.State
	mu  sync.Mutex
	jwt string
}

func (s *testState) GetJWT(context.Context) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jwt, true, nil
}
func (s *testState) SetJWT(_ context.Context, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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
			_, err := Retry(context.Background(), state, client, "expired", func(token string) error {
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
