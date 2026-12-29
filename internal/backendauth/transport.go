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
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// HTTPClient authenticates direct telemetry using the same manager as the API
// workflows. Gateway telemetry does not use this transport or the agent's JWT.
func (m *Manager) HTTPClient(base *http.Client) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	client := *base
	transport := base.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = &authTransport{manager: m, base: transport}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

type authTransport struct {
	manager *Manager
	base    http.RoundTripper
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// A RoundTripper must close the body even when authentication fails before
	// delegating to the underlying transport.
	delegated := false
	defer func() {
		if !delegated && req.Body != nil {
			_ = req.Body.Close()
		}
	}()

	s, err := t.manager.getSession(req.Context())
	if err != nil {
		return nil, err
	}
	origin, err := url.Parse(s.enrollment.BaseURL)
	if err != nil || !sameOrigin(req.URL, origin) {
		return nil, fmt.Errorf("telemetry endpoint must match the enrolled backend origin")
	}
	jwt, err := t.manager.token(req.Context(), s, "")
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		if err := t.manager.checkSession(req.Context(), s); err != nil {
			return nil, err
		}
		outbound := req.Clone(req.Context())
		outbound.Header.Set("Authorization", "Bearer "+jwt)
		delegated = true
		response, err := t.base.RoundTrip(outbound)
		if err != nil {
			return nil, err
		}
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			t.manager.observe(req.Context(), s, jwt, response.Header.Get("jwt_assertion"))
		}
		if response.StatusCode != http.StatusUnauthorized || attempt == 1 {
			return response, nil
		}
		// A byte limit cannot bound a stalled body. Close before recovering.
		_ = response.Body.Close()
		current, err := t.manager.getSession(req.Context())
		if err != nil {
			return nil, err
		}
		if current != s {
			return nil, ErrEnrollmentChanged
		}
		if req.GetBody == nil && req.Body != nil && req.Body != http.NoBody {
			return nil, fmt.Errorf("cannot replay authenticated telemetry request body")
		}
		jwt, err = t.manager.token(req.Context(), s, jwt)
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		if req.GetBody != nil {
			req.Body, err = req.GetBody()
			delegated = false
			if err != nil {
				return nil, fmt.Errorf("replay telemetry request: %w", err)
			}
		}
	}
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}
func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}
