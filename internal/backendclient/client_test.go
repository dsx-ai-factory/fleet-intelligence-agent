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

package backendclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClient_Enroll(t *testing.T) {
	t.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotAuth   string
		gotUA     string
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"jwtAssertion": "jwt-token"})
	}))
	defer server.Close()

	c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())

	jwt, err := c.Enroll(context.Background(), "sak-token")
	require.NoError(t, err)
	require.Equal(t, "jwt-token", jwt)
	require.Equal(t, http.MethodPost, gotMethod)
	require.Equal(t, "/v1/agent/enroll", gotPath)
	require.Equal(t, "Bearer sak-token", gotAuth)
	require.Equal(t, userAgent, gotUA)
}

func TestNew(t *testing.T) {
	t.Parallel()

	c, err := New("https://backend.example.com")
	require.NoError(t, err)
	require.NotNil(t, c)
}

func TestClient_UpsertNode(t *testing.T) {
	t.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotAuth   string
		gotReq    NodeUpsertRequest
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		_ = json.NewEncoder(w).Encode(NodeUpsertResponse{
			NodeGroup:   "resolved-group",
			ComputeZone: "resolved-zone",
		})
	}))
	defer server.Close()

	c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
	resp, err := c.UpsertNode(context.Background(), "node-1", &NodeUpsertRequest{Hostname: "node-1"}, "jwt-token")
	require.NoError(t, err)
	require.Equal(t, &NodeUpsertResponse{
		NodeGroup:   "resolved-group",
		ComputeZone: "resolved-zone",
	}, resp)
	require.Equal(t, http.MethodPut, gotMethod)
	require.Equal(t, "/v1/agent/nodes/node-1", gotPath)
	require.Equal(t, "Bearer jwt-token", gotAuth)
	require.Equal(t, "node-1", gotReq.Hostname)
}

func TestClient_GetNonce(t *testing.T) {
	t.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotAuth   string
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(NonceResponse{
			Nonce:        "abc123",
			JWTAssertion: "new-jwt",
		})
	}))
	defer server.Close()

	c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
	resp, err := c.GetNonce(context.Background(), "node-1", "jwt-token")
	require.NoError(t, err)
	require.Equal(t, "abc123", resp.Nonce)
	require.Equal(t, "new-jwt", resp.JWTAssertion)
	require.Equal(t, http.MethodPost, gotMethod)
	require.Equal(t, "/v1/agent/nodes/node-1/nonce", gotPath)
	require.Equal(t, "Bearer jwt-token", gotAuth)
}

func TestClient_SubmitAttestation(t *testing.T) {
	t.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotAuth   string
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
	err := c.SubmitAttestation(context.Background(), "node-1", &AttestationRequest{}, "jwt-token")
	require.NoError(t, err)
	require.Equal(t, http.MethodPost, gotMethod)
	require.Equal(t, "/v1/agent/nodes/node-1/attestation", gotPath)
	require.Equal(t, "Bearer jwt-token", gotAuth)
}

func TestClient_EnrollMapsHTTPStatus(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad token", http.StatusUnauthorized)
	}))
	defer server.Close()

	c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
	_, err := c.Enroll(context.Background(), "sak-token")
	require.Error(t, err)
	require.Contains(t, err.Error(), "incorrect")
}

func TestClient_ValidationErrors(t *testing.T) {
	t.Parallel()

	c := NewWithHTTPClient(mustParseURL(t, "https://backend.example.com"), nil)

	_, err := c.Enroll(context.Background(), "")
	require.ErrorContains(t, err, "sakToken cannot be empty")

	_, err = c.UpsertNode(context.Background(), "", &NodeUpsertRequest{}, "jwt")
	require.ErrorContains(t, err, "agentUUID cannot be empty")
	_, err = c.UpsertNode(context.Background(), "node-1", nil, "jwt")
	require.ErrorContains(t, err, "cannot be nil")
	_, err = c.UpsertNode(context.Background(), "node-1", &NodeUpsertRequest{}, "")
	require.ErrorContains(t, err, "jwt cannot be empty")

	_, err = c.GetNonce(context.Background(), "", "jwt")
	require.ErrorContains(t, err, "agentUUID cannot be empty")
	_, err = c.GetNonce(context.Background(), "node-1", "")
	require.ErrorContains(t, err, "jwt cannot be empty")

	err = c.SubmitAttestation(context.Background(), "", &AttestationRequest{}, "jwt")
	require.ErrorContains(t, err, "agentUUID cannot be empty")
	err = c.SubmitAttestation(context.Background(), "node-1", nil, "jwt")
	require.ErrorContains(t, err, "cannot be nil")
	err = c.SubmitAttestation(context.Background(), "node-1", &AttestationRequest{}, "")
	require.ErrorContains(t, err, "jwt cannot be empty")

	c = NewWithHTTPClient(nil, nil)
	_, err = c.Enroll(context.Background(), "sak-token")
	require.ErrorIs(t, err, errNilBaseURL)
}

func TestClient_RejectsRedirects(t *testing.T) {
	t.Parallel()

	redirected := false
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected = true
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
	_, err := c.Enroll(context.Background(), "sak-token")
	require.ErrorContains(t, err, errRedirectNotAllowed.Error())
	require.False(t, redirected)
}

func TestClient_ResponseValidationAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("missing jwt assertion in enroll", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{})
		}))
		defer server.Close()

		c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
		_, err := c.Enroll(context.Background(), "sak-token")
		require.ErrorContains(t, err, "missing jwtAssertion")
	})

	t.Run("missing nonce field", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{})
		}))
		defer server.Close()

		c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
		_, err := c.GetNonce(context.Background(), "node-1", "jwt-token")
		require.ErrorContains(t, err, "missing nonce")
	})

	t.Run("invalid json response", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("{invalid"))
		}))
		defer server.Close()

		c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
		_, err := c.UpsertNode(context.Background(), "node-1", &NodeUpsertRequest{Hostname: "node-1"}, "jwt-token")
		require.ErrorContains(t, err, "failed to parse backend response")

		_, err = c.GetNonce(context.Background(), "node-1", "jwt-token")
		require.ErrorContains(t, err, "failed to parse backend response")
	})

	t.Run("http client error", func(t *testing.T) {
		c := NewWithHTTPClient(mustParseURL(t, "https://backend.example.com"), &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("network boom")
			}),
		})
		_, err := c.UpsertNode(context.Background(), "node-1", &NodeUpsertRequest{Hostname: "node-1"}, "jwt-token")
		require.ErrorContains(t, err, "failed to make backend request")
	})

	t.Run("missing resolved membership field in upsert response", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{
				"nodeGroup": "group-a",
			})
		}))
		defer server.Close()

		c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
		_, err := c.UpsertNode(context.Background(), "node-1", &NodeUpsertRequest{}, "jwt-token")
		require.ErrorContains(t, err, "missing computeZone")
	})

	t.Run("oversized response body", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("a", maxResponseBodyBytes+10)))
		}))
		defer server.Close()

		c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
		_, err := c.GetNonce(context.Background(), "node-1", "jwt-token")
		require.ErrorContains(t, err, "response too large")
	})

	t.Run("oversized error response body keeps the status", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(strings.Repeat("a", maxResponseBodyBytes+10)))
		}))
		defer server.Close()

		c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
		_, err := c.GetNonce(context.Background(), "node-1", "jwt-token")
		require.ErrorContains(t, err, "response too large")
		var statusErr *HTTPStatusError
		require.ErrorAs(t, err, &statusErr)
		require.Equal(t, http.StatusServiceUnavailable, statusErr.StatusCode)
	})

	t.Run("unreadable error response body keeps the status", func(t *testing.T) {
		readErr := errors.New("connection reset")
		httpClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(iotest.ErrReader(readErr)),
				Header:     make(http.Header),
			}, nil
		})}

		c := NewWithHTTPClient(mustParseURL(t, "https://backend.example"), httpClient)
		_, err := c.GetNonce(context.Background(), "node-1", "jwt-token")
		require.ErrorIs(t, err, readErr)
		var statusErr *HTTPStatusError
		require.ErrorAs(t, err, &statusErr)
		require.Equal(t, http.StatusServiceUnavailable, statusErr.StatusCode)
	})
}

func TestClient_HandlerAssertionsDoNotRace(t *testing.T) {
	t.Parallel()

	var (
		mu     sync.Mutex
		method string
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		method = r.Method
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"jwtAssertion": "jwt-token"})
	}))
	defer server.Close()

	c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
	_, err := c.Enroll(context.Background(), "sak-token")
	require.NoError(t, err)

	mu.Lock()
	gotMethod := method
	mu.Unlock()
	assert.Equal(t, http.MethodPost, gotMethod)
}

func TestMapEnrollErrorStatuses(t *testing.T) {
	t.Parallel()

	cases := map[int]string{
		http.StatusBadRequest:         "correct format",
		http.StatusUnauthorized:       "incorrect",
		http.StatusForbidden:          "incorrect/expired",
		http.StatusNotFound:           "not found",
		http.StatusTooManyRequests:    "retry after some time",
		http.StatusBadGateway:         "temporary issue",
		http.StatusServiceUnavailable: "unavailable",
		http.StatusGatewayTimeout:     "slow to respond",
	}

	for status, want := range cases {
		got := mapEnrollError(&HTTPStatusError{StatusCode: status})
		require.ErrorContains(t, got, want)
		// The status stays reachable, so a JWT refresh can tell a 503 from a rejected token.
		var statusErr *HTTPStatusError
		require.ErrorAs(t, got, &statusErr)
		require.Equal(t, status, statusErr.StatusCode)
	}

	other := &HTTPStatusError{StatusCode: http.StatusTeapot}
	require.Equal(t, other, mapEnrollError(other))

	plain := errors.New("plain")
	require.Equal(t, plain, mapEnrollError(plain))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	require.NoError(t, err)
	return parsed
}

func TestClient_UpsertNodeResponse(t *testing.T) {
	resolved := NodeUpsertResponse{NodeGroup: "resolved-group", ComputeZone: "resolved-zone"}
	for _, tc := range []struct {
		name, body string
		want       NodeUpsertResponse
	}{
		{"without identity fields", `{"nodeGroup":"resolved-group","computeZone":"resolved-zone"}`, resolved},
		{"identity fields are ignored", `{"agentUUID":"other-source","nodeUUID":"different-source","nodeGroup":"resolved-group","computeZone":"resolved-zone"}`, resolved},
		{"empty placement is accepted", `{"nodeGroup":"","computeZone":""}`, NodeUpsertResponse{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.body)) }))
			defer server.Close()
			c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
			response, err := c.UpsertNode(context.Background(), "source-1", &NodeUpsertRequest{Hostname: "node-1"}, "jwt")
			require.NoError(t, err)
			require.Equal(t, &tc.want, response)
		})
	}
}

func TestClientJWTRefreshHandler(t *testing.T) {
	for _, failPersistence := range []bool{false, true} {
		t.Run(fmt.Sprintf("persistence failure=%t", failPersistence), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("jwt_assertion", "fresh-jwt")
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			sentinel := errors.New("cannot persist credentials")
			calls := 0
			ctx := WithJWTRefresh(context.Background(), func(_ context.Context, used, fresh string) error {
				calls++
				require.Equal(t, "used-jwt", used)
				require.Equal(t, "fresh-jwt", fresh)
				if failPersistence {
					return sentinel
				}
				return nil
			})
			c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
			err := c.SubmitAttestation(ctx, "node", &AttestationRequest{}, "used-jwt")
			if failPersistence {
				require.ErrorIs(t, err, sentinel)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, 1, calls)
		})
	}
}

func TestEnrollmentDoesNotInvokeJWTRefreshHandler(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("jwt_assertion", "header-jwt")
		_, _ = w.Write([]byte(`{"jwtAssertion":"enrolled-jwt"}`))
	}))
	defer server.Close()
	ctx := WithJWTRefresh(context.Background(), func(context.Context, string, string) error {
		t.Error("enrollment service key must not enter the JWT refresh handler")
		return errors.New("unexpected handler call")
	})
	c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
	token, err := c.Enroll(ctx, "sak")
	require.NoError(t, err)
	require.Equal(t, "enrolled-jwt", token)
}

func TestNonceBodyJWTUsesSharedRefreshHandler(t *testing.T) {
	for _, failPersistence := range []bool{false, true} {
		t.Run(fmt.Sprintf("persistence failure=%t", failPersistence), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"nonce":"nonce","jwtAssertion":"body-jwt"}`))
			}))
			defer server.Close()
			sentinel := errors.New("cannot persist credentials")
			calls := 0
			ctx := WithJWTRefresh(context.Background(), func(_ context.Context, used, fresh string) error {
				calls++
				require.Equal(t, "request-jwt", used)
				require.Equal(t, "body-jwt", fresh)
				if failPersistence {
					return sentinel
				}
				return nil
			})
			c := NewWithHTTPClient(mustParseURL(t, server.URL), server.Client())
			resp, err := c.GetNonce(ctx, "node", "request-jwt")
			if failPersistence {
				require.ErrorIs(t, err, sentinel)
				require.Nil(t, resp)
			} else {
				require.NoError(t, err)
				require.Equal(t, "nonce", resp.Nonce)
			}
			require.Equal(t, 1, calls)
		})
	}
}
