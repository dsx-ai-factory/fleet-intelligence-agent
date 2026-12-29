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

// Package backendauth owns the enrolled agent's shared authentication session.
package backendauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/endpoint"
)

var ErrNotEnrolled = errors.New("agent not enrolled")

// ErrEnrollmentChanged means a prepared request must be rebuilt for the new enrollment.
var ErrEnrollmentChanged = errors.New("agent enrollment changed during request")

type ClientFactory func(string) (backendclient.Client, error)
type EnrollmentSource func(context.Context) (agentstate.Enrollment, error)

// Manager is shared by all backend workflows in one agent process.
type Manager struct {
	source      EnrollmentSource
	factory     ClientFactory
	persist     func(context.Context, agentstate.Enrollment, string) error
	sessionLock chan struct{}
	active      *session
}

type session struct {
	enrollment agentstate.Enrollment
	mu         sync.Mutex
	jwt        string
	exchange   *tokenExchange
	persist    func(context.Context, agentstate.Enrollment, string) error
}

func New(source EnrollmentSource, factories ...ClientFactory) *Manager {
	factory := ClientFactory(backendclient.New)
	if len(factories) > 0 && factories[0] != nil {
		factory = factories[0]
	}
	return &Manager{source: source, factory: factory, sessionLock: make(chan struct{}, 1)}
}

// NewWithState restores the saved JWT and persists accepted token updates.
func NewWithState(state agentstate.State, factories ...ClientFactory) *Manager {
	m := New(state.GetEnrollment, factories...)
	m.persist = state.SaveJWT
	return m
}

func (m *Manager) getSession(ctx context.Context) (*session, error) {
	if m == nil || m.source == nil {
		return nil, ErrNotEnrolled
	}
	// Serialize source snapshots so a delayed older read cannot restore a
	// previous enrollment. Waiting on database I/O must remain cancellable.
	select {
	case m.sessionLock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-m.sessionLock }()
	enrollment, err := m.source(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(enrollment.BaseURL) == "" || strings.TrimSpace(enrollment.SAK) == "" {
		m.active = nil
		return nil, ErrNotEnrolled
	}
	baseURL, err := endpoint.DeriveBackendBaseURL(enrollment.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid enrollment endpoint: %w", err)
	}
	enrollment.BaseURL = strings.TrimRight(baseURL, "/")
	jwt := enrollment.JWT
	enrollment.JWT = "" // Token refreshes do not change the enrollment identity.
	if m.active == nil || m.active.enrollment != enrollment {
		m.active = &session{enrollment: enrollment, jwt: jwt, persist: m.persist}
	}
	return m.active, nil
}

func (s *session) currentJWT() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jwt
}

func (s *session) observe(ctx context.Context, requestJWT, refreshedJWT string) {
	if refreshedJWT == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jwt == requestJWT {
		s.setJWT(ctx, refreshedJWT)
	}
}

// Caller holds mu so token updates reach disk in the same order as memory.
func (s *session) setJWT(ctx context.Context, jwt string) {
	s.jwt = jwt
	if s.persist != nil {
		if err := s.persist(ctx, s.enrollment, jwt); err != nil {
			log.Logger.Warnw("Failed to persist agent JWT", "error", err)
		}
	}
}

// tokenExchange holds one in-flight result, including failures. Existing
// waiters keep this result after completion; a later caller may start a new one.
type tokenExchange struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	rejected string
	jwt      string
	err      error
}

// token coalesces initial acquisition and recovery, including failed exchanges.
// Each caller can cancel its own wait. The exchange is canceled only when all
// callers leave, so one workflow's timeout does not cancel another's recovery.
func (m *Manager) token(ctx context.Context, s *session, rejected string) (string, error) {
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		s.mu.Lock()
		if s.jwt != "" && s.jwt != rejected {
			jwt := s.jwt
			s.mu.Unlock()
			return jwt, nil
		}
		flight := s.exchange
		if flight == nil {
			exchangeCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			flight = &tokenExchange{done: make(chan struct{}), cancel: cancel, rejected: rejected}
			s.exchange = flight
			go m.runExchange(exchangeCtx, s, flight)
		}
		flight.waiters++
		s.mu.Unlock()
		jwt, err := m.waitForExchange(ctx, s, flight, rejected)
		// A recovery for A can finish by adopting B while this caller already knows
		// B was rejected. In that case it needs a separate recovery for B.
		if err == nil && jwt == rejected && flight.rejected != rejected {
			continue
		}
		return jwt, err
	}
}

func (m *Manager) waitForExchange(ctx context.Context, s *session, flight *tokenExchange, rejected string) (string, error) {
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		flight.waiters--
		if flight.waiters == 0 && s.exchange == flight {
			s.exchange = nil
			flight.cancel()
		}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-flight.done:
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A response may have supplied a usable token even after the exchange failed.
	if s.jwt != "" && s.jwt != rejected {
		return s.jwt, nil
	}
	return flight.jwt, flight.err
}

func (m *Manager) runExchange(ctx context.Context, s *session, flight *tokenExchange) {
	defer flight.cancel()
	jwt, err := m.acquireToken(ctx, s, flight.rejected)
	s.mu.Lock()
	defer s.mu.Unlock()
	flight.jwt, flight.err = jwt, err
	if s.exchange == flight {
		s.exchange = nil
	}
	close(flight.done)
}

func (m *Manager) acquireToken(ctx context.Context, s *session, rejected string) (string, error) {
	client, err := m.factory(s.enrollment.BaseURL)
	if err != nil {
		return "", fmt.Errorf("create backend client: %w", err)
	}
	jwt, err := client.Enroll(ctx, s.enrollment.SAK)
	// Cancellation takes precedence over using a concurrent response or replay.
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A successful in-flight response may already have supplied a usable JWT,
	// even if this SAK exchange failed or returned an empty token.
	if s.jwt != "" && s.jwt != rejected {
		return s.jwt, nil
	}
	if err != nil {
		return "", fmt.Errorf("acquire agent JWT: %w", err)
	}
	if jwt == "" {
		return "", errors.New("enrollment returned an empty JWT")
	}
	s.setJWT(ctx, jwt)
	return s.jwt, nil
}

// BackendBaseURL returns the endpoint and enrollment status from one session
// snapshot without acquiring a JWT. Read errors must not downgrade authentication.
func (m *Manager) BackendBaseURL(ctx context.Context) (string, bool, error) {
	s, err := m.getSession(ctx)
	if errors.Is(err, ErrNotEnrolled) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return s.enrollment.BaseURL, true, nil
}

// GetJWT reuses the saved JWT after restart or acquires one when none is stored.
// A changed SAK, endpoint, or enrollment revision starts a session.
func (m *Manager) GetJWT(ctx context.Context) (string, error) {
	s, err := m.getSession(ctx)
	if err != nil {
		return "", err
	}
	return m.token(ctx, s, "")
}

// Seed retains the JWT just obtained by the enrollment CLI for its initial sync.
func (m *Manager) Seed(ctx context.Context, jwt string) error {
	if jwt == "" {
		return errors.New("cannot seed an empty JWT")
	}
	s, err := m.getSession(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.setJWT(ctx, jwt)
	s.mu.Unlock()
	return nil
}

// Request uses the same session for inventory, nonce, and attestation. Both
// response carriers update the shared token, and a 401 is recovered and replayed once.
func (m *Manager) Request(ctx context.Context, request func(context.Context, backendclient.Client, string) error) error {
	s, err := m.getSession(ctx)
	if err != nil {
		return err
	}
	jwt, err := m.token(ctx, s, "")
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		if err := m.checkSession(ctx, s); err != nil {
			return err
		}
		client, err := m.factory(s.enrollment.BaseURL)
		if err != nil {
			return fmt.Errorf("create backend client: %w", err)
		}
		requestSession := s
		requestCtx := backendclient.WithJWTRefresh(ctx, func(ctx context.Context, used, fresh string) error {
			requestSession.observe(ctx, used, fresh)
			return nil
		})
		err = request(requestCtx, client, jwt)
		var status *backendclient.HTTPStatusError
		if attempt == 1 || !errors.As(err, &status) || status.StatusCode != http.StatusUnauthorized {
			return err
		}
		if err := m.checkSession(ctx, s); err != nil {
			return err
		}
		jwt, err = m.token(ctx, s, jwt)
		if err != nil {
			return err
		}
	}
}

// checkSession revalidates enrollment after token acquisition, which may block.
// This does not cancel requests that are already in flight when enrollment changes.
func (m *Manager) checkSession(ctx context.Context, expected *session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := m.getSession(ctx)
	if err != nil {
		return err
	}
	if current != expected {
		return ErrEnrollmentChanged
	}
	return nil
}
