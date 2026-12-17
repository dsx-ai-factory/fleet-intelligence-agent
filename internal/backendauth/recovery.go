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

// Package backendauth recovers agent credentials for direct backend requests.
package backendauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
)

// Serialize recovery within the agent process, even when workflows have distinct state handles.
var recoveryLock = make(chan struct{}, 1)

// withJWTRefresh persists header and legacy nonce-body refreshes independently
// of telemetry. Serialize with recovery and ignore responses using an older JWT.
func withJWTRefresh(ctx context.Context, state agentstate.State) context.Context {
	return backendclient.WithJWTRefresh(ctx, func(ctx context.Context, requestJWT, refreshedJWT string) error {
		select {
		case recoveryLock <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		defer func() { <-recoveryLock }()
		storedJWT, ok, err := state.GetJWT(ctx)
		if err != nil {
			return err
		}
		if !ok || storedJWT != requestJWT {
			return nil
		}
		return state.SetJWT(ctx, refreshedJWT)
	})
}

// Retry installs JWT refresh handling for every request and retries a backend
// 401 once with a recovered JWT. The callback must use the supplied context.
// It returns the token used for the final request, including on retry failure.
func Retry(ctx context.Context, state agentstate.State, client backendclient.Client, jwt string, request func(context.Context, string) error) (string, error) {
	ctx = withJWTRefresh(ctx, state)
	// A nonce response or another workflow may have refreshed the shared token
	// since the caller read it. Use that token without an avoidable 401.
	if current, ok, err := state.GetJWT(ctx); err != nil {
		return jwt, err
	} else if ok && current != "" {
		jwt = current
	}
	err := request(ctx, jwt)
	var status *backendclient.HTTPStatusError
	if !errors.As(err, &status) || status.StatusCode != http.StatusUnauthorized {
		return jwt, err
	}
	token, err := recoverJWT(ctx, state, client, jwt)
	if err != nil {
		return jwt, err
	}
	return token, request(ctx, token)
}

func recoverJWT(ctx context.Context, state agentstate.State, client backendclient.Client, rejected string) (string, error) {
	select {
	case recoveryLock <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-recoveryLock }()
	token, ok, err := state.GetJWT(ctx)
	if err != nil {
		return "", fmt.Errorf("read agent JWT for backend retry: %w", err)
	}
	if ok && token != "" && token != rejected {
		return token, nil
	}
	sak, ok, err := state.GetSAK(ctx)
	if err != nil {
		return "", fmt.Errorf("read enrollment credential for backend recovery: %w", err)
	}
	if !ok || sak == "" {
		return "", fmt.Errorf("backend authentication failed: no enrollment credential available")
	}
	token, err = client.Enroll(ctx, sak)
	if err != nil {
		return "", fmt.Errorf("refresh agent JWT for backend: %w", err)
	}
	if token == "" {
		return "", fmt.Errorf("refresh agent JWT for backend: empty token")
	}
	if err := state.SetJWT(ctx, token); err != nil {
		return "", fmt.Errorf("persist refreshed agent JWT for backend: %w", err)
	}
	return token, nil
}
