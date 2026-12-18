// SPDX-FileCopyrightText: Copyright (c) 2025, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package writer

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	"google.golang.org/protobuf/proto"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendauth"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/exporter/collector"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/exporter/converter"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/validation/outbound"
)

const (
	// defaultRetryDelay is the default delay between retry attempts
	defaultRetryDelay = 5 * time.Second

	// maxRetryAfter caps the wait a server can request with Retry-After, so a
	// large value cannot hold an export for a long time.
	maxRetryAfter = 60 * time.Second
)

// HTTPError represents an HTTP error with status code
type HTTPError struct {
	StatusCode int
	Status     string
	Message    string
	// RetryAfter is the wait the server requested with Retry-After on a 429 or
	// 503 response, capped at maxRetryAfter. Zero means no usable value.
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("HTTP %d %s: %s", e.StatusCode, e.Status, e.Message)
	}
	return fmt.Sprintf("HTTP %d %s", e.StatusCode, e.Status)
}

// JWTRefreshFunc is a function type for refreshing JWT tokens
type JWTRefreshFunc func(ctx context.Context) (string, error)

// HTTPWriter defines the interface for sending health data via HTTP
type HTTPWriter interface {
	Send(ctx context.Context, data *collector.HealthData, metricsEndpoint string, logsEndpoint string, maxRetries int, authToken string) (newToken string, err error)
	SetJWTRefreshFunc(refreshFunc JWTRefreshFunc)
}

// httpWriter implements the HTTPWriter interface
type httpWriter struct {
	httpClient     *http.Client
	otlpConverter  converter.OTLPConverter
	jwtRefreshFunc JWTRefreshFunc
	collectorMode  bool
}

// NewHTTPWriter creates a new HTTP writer
func NewHTTPWriter(httpClient *http.Client, otlpConverter converter.OTLPConverter) HTTPWriter {
	return &httpWriter{
		httpClient:    httpClient,
		otlpConverter: otlpConverter,
	}
}

// NewCollectorHTTPWriter creates a writer that never exchanges agent JWTs with a collector.
func NewCollectorHTTPWriter(httpClient *http.Client, otlpConverter converter.OTLPConverter) HTTPWriter {
	return &httpWriter{httpClient: httpClient, otlpConverter: otlpConverter, collectorMode: true}
}

// NewManagedHTTPWriter delegates authentication and 401 recovery to its HTTP transport.
func NewManagedHTTPWriter(client *http.Client, converter converter.OTLPConverter) HTTPWriter {
	return &httpWriter{httpClient: client, otlpConverter: converter, collectorMode: true}
}

// SetJWTRefreshFunc sets the JWT refresh function
func (w *httpWriter) SetJWTRefreshFunc(refreshFunc JWTRefreshFunc) {
	w.jwtRefreshFunc = refreshFunc
}

// Send sends health data to the specified endpoint
func (w *httpWriter) Send(ctx context.Context, data *collector.HealthData, metricsEndpoint string, logsEndpoint string, maxRetries int, authToken string) (string, error) {
	if data == nil {
		return "", fmt.Errorf("nil HealthData")
	}
	if w.collectorMode {
		authToken = ""
	}

	// Convert to OTLP format
	otlpData := w.otlpConverter.Convert(data)
	outbound.LogIssues("exporter-http-writer", "OTLPData", outbound.ValidateOTLPPayload(otlpData),
		"collection_id", data.CollectionID,
		"machine_id", data.MachineID)

	var newToken string
	// sendErrs collects per-signal send failures so a metrics failure does not
	// stop logs from being attempted, but is still reported to the caller.
	var sendErrs []error

	// Send metrics first
	if otlpData.Metrics != nil && len(otlpData.Metrics.ResourceMetrics) > 0 && metricsEndpoint != "" {
		metricsBytes, err := proto.Marshal(otlpData.Metrics)
		if err != nil {
			return "", fmt.Errorf("failed to marshal OTLP metrics data: %w", err)
		}

		token, err := w.sendOTLPRequestWithRetry(ctx, metricsBytes, "metrics", data.CollectionID, data.MachineID, metricsEndpoint, maxRetries, authToken)
		if err != nil {
			// Both signals belong to this prepared export. Do not send logs
			// under a new enrollment after metrics detected a session change.
			if errors.Is(err, backendauth.ErrEnrollmentChanged) {
				return newToken, fmt.Errorf("enrollment changed during metrics export: %w", err)
			}
			log.Logger.Errorw("Failed to send metrics data after all retries",
				"collection_id", data.CollectionID,
				"error", err,
				"size_bytes", len(metricsBytes))
			// Continue to send logs even if metrics fail
			sendErrs = append(sendErrs, fmt.Errorf("failed to send metrics data: %w", err))
		}
		if token != "" {
			newToken = token
			authToken = token
		}
	}

	// Send logs
	if otlpData.Logs != nil && len(otlpData.Logs.ResourceLogs) > 0 && logsEndpoint != "" {
		logsBytes, err := proto.Marshal(otlpData.Logs)
		if err != nil {
			return newToken, fmt.Errorf("failed to marshal OTLP logs data: %w", err)
		}

		token, err := w.sendOTLPRequestWithRetry(ctx, logsBytes, "logs", data.CollectionID, data.MachineID, logsEndpoint, maxRetries, authToken)
		if err != nil {
			sendErrs = append(sendErrs, fmt.Errorf("failed to send critical logs data (includes events): %w", err))
		}
		if token != "" {
			newToken = token
		}
	}

	// Return any refreshed token alongside the error so the caller can still
	// retain it in memory when only one signal failed.
	if err := errors.Join(sendErrs...); err != nil {
		return newToken, err
	}

	log.Logger.Infow("Successfully sent health data", "metrics_endpoint", metricsEndpoint, "logs_endpoint", logsEndpoint)
	return newToken, nil
}

// sendOTLPRequestWithRetry sends the OTLP data with retry logic
func (w *httpWriter) sendOTLPRequestWithRetry(ctx context.Context, reqData []byte, dataType, collectionID, machineID, endpoint string, maxRetries int, authToken string) (string, error) {
	if maxRetries <= 0 {
		maxRetries = 1 // At least one attempt
	}

	currentAuthToken := authToken
	// Remember the latest JWT obtained from a response header or re-enrollment.
	// Return it even if the replay has no refresh header or fails, so the caller
	// can save it and use it for subsequent uploads, including logs.
	var refreshedToken string
	var lastErr error
	jwtRefreshAttempted := false

	for attempt := 1; attempt <= maxRetries; attempt++ {
		token, err := w.sendOTLPRequest(ctx, reqData, dataType, collectionID, machineID, endpoint, currentAuthToken)
		if err == nil {
			if attempt > 1 {
				log.Logger.Infow("Request succeeded after retries",
					"data_type", dataType,
					"collection_id", collectionID,
					"attempt", attempt,
					"total_attempts", maxRetries)
			}
			// token is only this response's refresh header. An empty header must
			// not discard a JWT obtained by re-enrollment before this replay.
			if token != "" {
				refreshedToken = token
			}
			return refreshedToken, nil
		}

		lastErr = err

		// Check if this is a 401 Unauthorized error and we haven't tried JWT refresh yet
		if !w.collectorMode && w.isUnauthorizedError(err) && !jwtRefreshAttempted && w.jwtRefreshFunc != nil {
			log.Logger.Infow("Received 401 Unauthorized, attempting JWT token refresh",
				"data_type", dataType,
				"collection_id", collectionID,
				"attempt", attempt)

			// Attempt to refresh JWT token
			newJWT, refreshErr := w.jwtRefreshFunc(ctx)
			if refreshErr != nil {
				log.Logger.Errorw("Failed to refresh JWT token",
					"error", refreshErr,
					"data_type", dataType,
					"collection_id", collectionID)
				if !isRetryableRefreshError(refreshErr) {
					return refreshedToken, fmt.Errorf("non-retryable JWT refresh error on attempt %d: %w", attempt, refreshErr)
				}
				// A temporary refresh failure is retried like a failed send; the
				// next 401 attempts the refresh again.
				err, lastErr = refreshErr, refreshErr
			} else {
				log.Logger.Infow("Successfully refreshed JWT token, retrying request",
					"data_type", dataType,
					"collection_id", collectionID)
				currentAuthToken = newJWT
				refreshedToken = newJWT
				jwtRefreshAttempted = true
				// Don't increment attempt counter for JWT refresh retry
				// Next push should use the new JWT token and succeed
				attempt--
				continue
			}
		}

		// Stop early when another attempt cannot succeed, for example on 400 or 403.
		if !isRetryableError(err) {
			log.Logger.Errorw("Request failed with a non-retryable error",
				"data_type", dataType,
				"collection_id", collectionID,
				"endpoint", endpoint,
				"attempt", attempt,
				"error", err)
			return refreshedToken, fmt.Errorf("non-retryable error on attempt %d: %w", attempt, err)
		}

		// If this was the last attempt, don't wait
		if attempt >= maxRetries {
			break
		}

		delay, jitter := retryDelay(err)
		log.Logger.Warnw("Request failed, retrying",
			"data_type", dataType,
			"collection_id", collectionID,
			"attempt", attempt,
			"total_attempts", maxRetries,
			"delay_seconds", delay.Seconds(),
			"jitter_ms", jitter.Milliseconds(),
			"error", err)

		// Wait before retrying (with context cancellation support)
		select {
		case <-ctx.Done():
			return refreshedToken, ctx.Err()
		case <-time.After(delay):
			// Continue to next attempt
		}
	}

	log.Logger.Errorw("All retry attempts failed",
		"data_type", dataType,
		"collection_id", collectionID,
		"endpoint", endpoint,
		"total_attempts", maxRetries,
		"final_error", lastErr)

	return refreshedToken, fmt.Errorf("failed after %d attempts: %w", maxRetries, lastErr)
}

// sendOTLPRequest sends a single OTLP request
func (w *httpWriter) sendOTLPRequest(ctx context.Context, reqData []byte, dataType, collectionID, machineID, endpoint string, authToken string) (string, error) {
	contentType := "application/x-protobuf"

	// Create HTTP request
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewBuffer(reqData))
	if err != nil {
		return "", fmt.Errorf("failed to create HTTP request: %w", err)
	}

	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "fleetint-exporter")
	req.Header.Set("X-Machine-ID", machineID)
	req.Header.Set("X-Data-Type", dataType)
	req.Header.Set("X-Collection-ID", collectionID)
	req.Header.Set("X-Agent-Mode", "direct-inventory-write")

	if !w.collectorMode && authToken != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", authToken))
	}

	// Send request
	resp, err := w.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to send HTTP request: %w", err)
	}
	defer resp.Body.Close()

	if resp.Request == nil || resp.Request.URL == nil || req.URL == nil {
		return "", fmt.Errorf("failed to validate response origin")
	}
	if resp.Request.URL.Scheme != req.URL.Scheme || resp.Request.URL.Host != req.URL.Host {
		log.Logger.Warnw("rejecting response from mismatched origin",
			"configured_origin", req.URL.Scheme+"://"+req.URL.Host,
			"response_origin", resp.Request.URL.Scheme+"://"+resp.Request.URL.Host,
			"endpoint", endpoint,
			"data_type", dataType)
		return "", fmt.Errorf("response origin mismatch")
	}

	// Check response status
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		httpErr := &HTTPError{
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
			Message:    "request failed",
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			httpErr.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		}
		return "", httpErr
	}

	// Check for JWT token refresh in response headers
	var newToken string
	if headerToken := resp.Header.Get("jwt_assertion"); !w.collectorMode && headerToken != "" {
		newToken = headerToken
		log.Logger.Infow("Received refreshed JWT token from response header",
			"endpoint", endpoint,
			"data_type", dataType,
			"token_length", len(newToken))
	}

	return newToken, nil
}

// isUnauthorizedError checks if the error indicates a 401 Unauthorized response
func (w *httpWriter) isUnauthorizedError(err error) bool {
	if err == nil {
		return false
	}

	// Use errors.As to check for HTTPError type and inspect status code
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusUnauthorized
	}

	return false
}

// isRetryableError reports whether a failed OTLP request can succeed when it is
// sent again. Errors without an HTTP response, such as a refused connection or a
// timeout, are retried. Of the HTTP errors, only 429, 500, 502, 503 and 504 are
// retried. Other statuses, such as 400, 401, 403, 404 and 501, return the same
// result on every attempt. A 401 gets one retry with a refreshed JWT before this
// check, so a second 401 means the refreshed token was rejected too.
func isRetryableError(err error) bool {
	// Managed telemetry can fail during SAK exchange before any upload response.
	if errors.Is(err, backendauth.ErrNotEnrolled) || errors.Is(err, backendauth.ErrEnrollmentChanged) {
		return false
	}
	var statusErr *backendclient.HTTPStatusError
	if errors.As(err, &statusErr) {
		return isRetryableStatus(statusErr.StatusCode)
	}

	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		return true
	}
	return isRetryableStatus(httpErr.StatusCode)
}

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// isRetryableRefreshError reports whether a failed JWT refresh can succeed on a
// later attempt: the backend could not be reached or timed out, or it answered
// 429, 500, 502, 503 or 504. A rejected SAK token or missing enrollment data cannot.
func isRetryableRefreshError(err error) bool {
	var statusErr *backendclient.HTTPStatusError
	if errors.As(err, &statusErr) {
		return isRetryableStatus(statusErr.StatusCode)
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// retryDelay returns how long to wait before the next attempt, and the jitter
// it includes. A Retry-After value from the server is used as is; otherwise the
// delay is defaultRetryDelay plus jitter of up to half of it, to prevent a
// thundering herd.
func retryDelay(err error) (time.Duration, time.Duration) {
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr.RetryAfter > 0 {
		return httpErr.RetryAfter, 0
	}

	jitter := calculateJitter(defaultRetryDelay / 2)
	return defaultRetryDelay + jitter, jitter
}

// parseRetryAfter parses a Retry-After header value, either delay-seconds or an
// HTTP date, into a wait from now. It returns zero for an empty, invalid or past
// value, and caps the result at maxRetryAfter.
func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}

	var wait time.Duration
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds >= int64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		wait = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = at.Sub(now)
	} else {
		return 0
	}

	if wait <= 0 {
		return 0
	}
	return min(wait, maxRetryAfter)
}

// calculateJitter returns a random duration between 0 and maxJitter to prevent thundering herd
func calculateJitter(maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return 0
	}

	// Generate cryptographically secure random number
	maxMs := int64(maxJitter / time.Millisecond)
	if maxMs <= 0 {
		return 0
	}

	randomMs, err := rand.Int(rand.Reader, big.NewInt(maxMs))
	if err != nil {
		log.Logger.Warnw("Failed to generate secure random jitter, using fallback", "error", err)
		// Fallback to simple time-based pseudo-random
		return time.Duration(time.Now().UnixNano()%maxMs) * time.Millisecond
	}

	return time.Duration(randomMs.Int64()) * time.Millisecond
}
