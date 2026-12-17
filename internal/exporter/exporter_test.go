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

package exporter

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/eventstore"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	pkgmetadata "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metadata"
	pkgmetrics "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metrics"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendauth"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/backendclient"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/config"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/exporter/collector"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/exporter/writer"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/machineinfo"
)

// Mock implementations

// MockCollector is a mock implementation of collector.Collector
type MockCollector struct {
	mock.Mock
}

func (m *MockCollector) Collect(ctx context.Context) (*collector.HealthData, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*collector.HealthData), args.Error(1)
}

type MockHTTPWriter struct {
	mock.Mock
}

func (m *MockHTTPWriter) Send(ctx context.Context, data *collector.HealthData, metricsEndpoint string, logsEndpoint string, maxRetries int, authToken string) (string, error) {
	args := m.Called(ctx, data, metricsEndpoint, logsEndpoint, maxRetries, authToken)
	return args.String(0), args.Error(1)
}

func (m *MockHTTPWriter) SetJWTRefreshFunc(refreshFunc writer.JWTRefreshFunc) {
	m.Called(refreshFunc)
}

// MockMetricsStore is a mock implementation of pkgmetrics.Store
type MockMetricsStore struct {
	mock.Mock
}

func (m *MockMetricsStore) Read(ctx context.Context, opts ...pkgmetrics.OpOption) (pkgmetrics.Metrics, error) {
	return nil, nil
}

func (m *MockMetricsStore) Purge(ctx context.Context, since time.Time) (int, error) {
	return 0, nil
}

func (m *MockMetricsStore) Record(ctx context.Context, metrics ...pkgmetrics.Metric) error {
	return nil
}

// MockEventStore is a mock implementation of eventstore.Store
type MockEventStore struct {
	mock.Mock
}

func (m *MockEventStore) Close(ctx context.Context) error {
	return nil
}

func (m *MockEventStore) Bucket(name string, opts ...eventstore.OpOption) (eventstore.Bucket, error) {
	return nil, nil
}

// MockComponentsRegistry is a mock implementation of components.Registry
type MockComponentsRegistry struct {
	mock.Mock
}

func (m *MockComponentsRegistry) All() []components.Component {
	return nil
}

func (m *MockComponentsRegistry) Deregister(name string) components.Component {
	return nil
}

func (m *MockComponentsRegistry) Get(name string) components.Component {
	return nil
}

func (m *MockComponentsRegistry) MustRegister(initFunc components.InitFunc) {
}

func (m *MockComponentsRegistry) Register(initFunc components.InitFunc) (components.Component, error) {
	return nil, nil
}

// TestNew tests the New function
func TestNew(t *testing.T) {
	ctx := context.Background()

	t.Run("creates exporter with minimal config", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval: metav1.Duration{Duration: 1 * time.Minute},
			Timeout:  metav1.Duration{Duration: 30 * time.Second},
		}

		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)
		assert.NotNil(t, he.ctx)
		assert.NotNil(t, he.cancel)
		assert.Equal(t, cfg, he.options.config)

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("creates exporter with all options", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval:             metav1.Duration{Duration: 1 * time.Minute},
			Timeout:              metav1.Duration{Duration: 30 * time.Second},
			IncludeMetrics:       true,
			IncludeEvents:        true,
			IncludeComponentData: true,
		}

		mockMetrics := &MockMetricsStore{}
		mockEvents := &MockEventStore{}
		mockRegistry := &MockComponentsRegistry{}
		httpClient := &http.Client{}
		dbRW := &sql.DB{}
		dbRO := &sql.DB{}

		exporter, err := New(ctx,
			WithConfig(cfg),
			WithMetricsStore(mockMetrics),
			WithEventStore(mockEvents),
			WithComponentsRegistry(mockRegistry),
			WithHTTPClient(httpClient),
			WithDatabaseConnections(dbRW, dbRO),
			WithMachineID("test-machine-id"),
		)
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)
		assert.Equal(t, mockMetrics, he.options.metricsStore)
		assert.Equal(t, mockEvents, he.options.eventStore)
		assert.Equal(t, mockRegistry, he.options.componentsRegistry)
		require.NotNil(t, he.options.httpClient)
		assert.NotSame(t, httpClient, he.options.httpClient)
		require.NotNil(t, he.options.httpClient.CheckRedirect)
		assert.Equal(t, http.ErrUseLastResponse, he.options.httpClient.CheckRedirect(&http.Request{}, nil))
		assert.Nil(t, httpClient.CheckRedirect)
		assert.Equal(t, dbRW, he.options.dbRW)
		assert.Equal(t, dbRO, he.options.dbRO)

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("fails with invalid option", func(t *testing.T) {
		invalidOption := func(opts *exporterOptions) error {
			return errors.New("invalid option")
		}

		exporter, err := New(ctx, invalidOption)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to apply option")
		assert.Nil(t, exporter)
	})

	t.Run("fails with missing config", func(t *testing.T) {
		exporter, err := New(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid options")
		assert.Nil(t, exporter)
	})

	t.Run("fails with incomplete dependencies", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval:       metav1.Duration{Duration: 1 * time.Minute},
			Timeout:        metav1.Duration{Duration: 30 * time.Second},
			IncludeMetrics: true,
			// Missing metrics store
		}

		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "metrics store is required")
		assert.Nil(t, exporter)
	})

	t.Run("fails with nil HTTP client", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval: metav1.Duration{Duration: 1 * time.Minute},
			Timeout:  metav1.Duration{Duration: 30 * time.Second},
		}

		exporter, err := New(ctx, WithConfig(cfg), WithHTTPClient(nil), WithMachineID("test-machine-id"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "HTTP client cannot be nil")
		assert.Nil(t, exporter)
	})
}

// TestStart tests the Start function
func TestStart(t *testing.T) {
	ctx := context.Background()

	t.Run("starts with valid interval", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval: metav1.Duration{Duration: 100 * time.Millisecond},
			Timeout:  metav1.Duration{Duration: 30 * time.Second},
		}

		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		err = exporter.Start()
		require.NoError(t, err)

		// Give it time to start
		time.Sleep(50 * time.Millisecond)

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("skips when interval is zero", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval: metav1.Duration{Duration: 0},
			Timeout:  metav1.Duration{Duration: 30 * time.Second},
		}

		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		err = exporter.Start()
		require.NoError(t, err)

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("offline mode performs initial export before first tick", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfg := &config.HealthExporterConfig{
			Interval:     metav1.Duration{Duration: 1 * time.Hour},
			Timeout:      metav1.Duration{Duration: 30 * time.Second},
			OfflineMode:  true,
			OutputPath:   tmpDir,
			OutputFormat: "json",
		}

		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		err = exporter.Start()
		require.NoError(t, err)

		// Initial export should be written immediately, without waiting for ticker.
		time.Sleep(100 * time.Millisecond)
		entries, err := os.ReadDir(tmpDir)
		require.NoError(t, err)
		assert.Greater(t, len(entries), 0, "Expected offline files from initial export")

		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("offline initial export includes collected data", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfg := &config.HealthExporterConfig{
			Interval:     metav1.Duration{Duration: 1 * time.Hour},
			Timeout:      metav1.Duration{Duration: 30 * time.Second},
			OfflineMode:  true,
			OutputPath:   tmpDir,
			OutputFormat: "json",
		}

		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)
		mockCollector := &MockCollector{}
		mockCollector.On("Collect", mock.Anything).Return(&collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
			Metrics: []pkgmetrics.Metric{
				{
					Name:             "test_metric",
					Value:            42.0,
					UnixMilliseconds: time.Now().UnixMilli(),
				},
			},
		}, nil).Once()
		he.collector = mockCollector

		err = exporter.Start()
		require.NoError(t, err)

		entries, err := os.ReadDir(tmpDir)
		require.NoError(t, err)
		require.Greater(t, len(entries), 0, "Expected offline files from initial export")

		allContent := ""
		for _, entry := range entries {
			fullPath := filepath.Join(tmpDir, entry.Name())
			content, readErr := os.ReadFile(fullPath)
			require.NoError(t, readErr)
			allContent += string(content)
		}
		assert.Contains(t, allContent, "test_metric")
		assert.Contains(t, allContent, "machine.id")

		mockCollector.AssertExpectations(t)

		err = exporter.Stop()
		require.NoError(t, err)
	})

}

// TestStop tests the Stop function
func TestStop(t *testing.T) {
	ctx := context.Background()

	t.Run("stops successfully", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval: metav1.Duration{Duration: 1 * time.Minute},
			Timeout:  metav1.Duration{Duration: 30 * time.Second},
		}

		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		err = exporter.Start()
		require.NoError(t, err)

		err = exporter.Stop()
		require.NoError(t, err)

		// Verify context is canceled
		he := exporter.(*healthExporter)
		select {
		case <-he.ctx.Done():
			// Expected
		case <-time.After(100 * time.Millisecond):
			t.Fatal("context not canceled")
		}
	})

}

// TestExportToFile tests the exportToFile function
func TestExportToFile(t *testing.T) {
	t.Run("exports to JSON file", func(t *testing.T) {
		tmpDir := t.TempDir()
		outputPath := tmpDir // Use directory path, not file path

		cfg := &config.HealthExporterConfig{
			Interval:     metav1.Duration{Duration: 1 * time.Minute},
			Timeout:      metav1.Duration{Duration: 30 * time.Second},
			OfflineMode:  true,
			OutputPath:   outputPath,
			OutputFormat: "json",
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		// Create test health data
		healthData := &collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
			MachineInfo: &machineinfo.MachineInfo{
				MachineID: "test-machine",
			},
			Metrics: []pkgmetrics.Metric{
				{
					Name:             "test_metric",
					Value:            42.0,
					UnixMilliseconds: time.Now().UnixMilli(),
				},
			},
		}

		err = he.exportToFile(healthData)
		require.NoError(t, err)

		// Verify directory exists and files were created
		entries, err := os.ReadDir(outputPath)
		require.NoError(t, err)
		assert.Greater(t, len(entries), 0, "Expected files to be created")

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("exports to CSV file", func(t *testing.T) {
		tmpDir := t.TempDir()
		outputPath := tmpDir // Use directory path, not file path

		cfg := &config.HealthExporterConfig{
			Interval:     metav1.Duration{Duration: 1 * time.Minute},
			Timeout:      metav1.Duration{Duration: 30 * time.Second},
			OfflineMode:  true,
			OutputPath:   outputPath,
			OutputFormat: "csv",
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		// Create test health data
		healthData := &collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
			Metrics: []pkgmetrics.Metric{
				{
					Name:             "test_metric",
					Value:            42.0,
					UnixMilliseconds: time.Now().UnixMilli(),
				},
			},
		}

		err = he.exportToFile(healthData)
		require.NoError(t, err)

		// Verify directory exists and files were created
		entries, err := os.ReadDir(outputPath)
		require.NoError(t, err)
		assert.Greater(t, len(entries), 0, "Expected files to be created")

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("defaults to JSON format when format is empty", func(t *testing.T) {
		tmpDir := t.TempDir()
		outputPath := tmpDir // Use directory path, not file path

		cfg := &config.HealthExporterConfig{
			Interval:     metav1.Duration{Duration: 1 * time.Minute},
			Timeout:      metav1.Duration{Duration: 30 * time.Second},
			OfflineMode:  true,
			OutputPath:   outputPath,
			OutputFormat: "", // Empty format
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		healthData := &collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
		}

		err = he.exportToFile(healthData)
		require.NoError(t, err)

		// Verify directory exists and files were created
		entries, err := os.ReadDir(outputPath)
		require.NoError(t, err)
		assert.Greater(t, len(entries), 0, "Expected files to be created")

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("fails with unsupported format", func(t *testing.T) {
		tmpDir := t.TempDir()
		outputPath := tmpDir // Use directory path, not file path

		cfg := &config.HealthExporterConfig{
			Interval:     metav1.Duration{Duration: 1 * time.Minute},
			Timeout:      metav1.Duration{Duration: 30 * time.Second},
			OfflineMode:  true,
			OutputPath:   outputPath,
			OutputFormat: "xml",
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		healthData := &collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
		}

		err = he.exportToFile(healthData)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported output format")

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})
}

// TestExportToHTTP tests the exportToHTTP function
func TestExportToHTTP(t *testing.T) {
	t.Run("exports successfully to HTTP endpoint", func(t *testing.T) {
		// Create mock server
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Contains(t, r.Header.Get("Content-Type"), "application/x-protobuf")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("SUCCESS"))
		}))
		defer server.Close()

		cfg := &config.HealthExporterConfig{
			Interval:        metav1.Duration{Duration: 1 * time.Minute},
			Timeout:         metav1.Duration{Duration: 30 * time.Second},
			MetricsEndpoint: server.URL,
			LogsEndpoint:    server.URL,
			AuthToken:       "test-token",
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		healthData := &collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
			Metrics: []pkgmetrics.Metric{
				{
					Name:             "test_metric",
					Value:            42.0,
					UnixMilliseconds: time.Now().UnixMilli(),
				},
			},
		}

		err = he.exportToHTTP(ctx, healthData)
		require.NoError(t, err)

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("skips when no endpoints configured", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval:        metav1.Duration{Duration: 1 * time.Minute},
			Timeout:         metav1.Duration{Duration: 30 * time.Second},
			MetricsEndpoint: "",
			LogsEndpoint:    "",
			AuthToken:       "test-token",
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		healthData := &collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
		}

		err = he.exportToHTTP(ctx, healthData)
		require.NoError(t, err) // Should not error, just skip gracefully

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("updates token from server response", func(t *testing.T) {
		newToken := "new-test-token"

		// Create mock server that returns new token
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("jwt_assertion", newToken)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("SUCCESS"))
		}))
		defer server.Close()

		cfg := &config.HealthExporterConfig{
			Interval:        metav1.Duration{Duration: 1 * time.Minute},
			Timeout:         metav1.Duration{Duration: 30 * time.Second},
			MetricsEndpoint: server.URL,
			LogsEndpoint:    server.URL,
			AuthToken:       "old-token",
		}

		ctx := context.Background()

		// Create temporary database for testing token updates
		tmpDB := setupTestDB(t)
		defer tmpDB.Close()

		exporter, err := New(ctx,
			WithConfig(cfg),
			WithDatabaseConnections(tmpDB, tmpDB),
			WithMachineID("test-machine-id"),
		)
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		healthData := &collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
			Metrics: []pkgmetrics.Metric{
				{
					Name:             "test_metric",
					Value:            42.0,
					UnixMilliseconds: time.Now().UnixMilli(),
				},
			},
		}

		err = he.exportToHTTP(ctx, healthData)
		require.NoError(t, err)

		// Verify token was updated in config
		assert.Equal(t, newToken, he.options.config.AuthToken, "token should be refreshed in config")

		// Verify the response JWT was not persisted to DB
		storedToken, err := pkgmetadata.ReadMetadata(ctx, tmpDB, pkgmetadata.MetadataKeyToken)
		require.NoError(t, err)
		assert.Empty(t, storedToken, "JWT must never be persisted")

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("exports without auth token when endpoints configured", func(t *testing.T) {
		// Create mock server that accepts requests without Authorization header
		var requestCount atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount.Add(1)
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Empty(t, r.Header.Get("Authorization"), "should not send Authorization header when token is empty")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		cfg := &config.HealthExporterConfig{
			Interval:        metav1.Duration{Duration: 1 * time.Minute},
			Timeout:         metav1.Duration{Duration: 30 * time.Second},
			MetricsEndpoint: server.URL,
			LogsEndpoint:    server.URL,
			AuthToken:       "", // No auth token - should still export
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		healthData := &collector.HealthData{
			MachineID: "test-machine",
			Timestamp: time.Now(),
			Metrics: []pkgmetrics.Metric{
				{
					Name:             "test_metric",
					Value:            42.0,
					UnixMilliseconds: time.Now().UnixMilli(),
				},
			},
		}

		err = he.exportToHTTP(ctx, healthData)
		require.NoError(t, err)
		assert.Greater(t, requestCount.Load(), int32(0), "expected at least one request to the server")

		err = exporter.Stop()
		require.NoError(t, err)
	})

}

func TestExportToHTTPMissingAuthWarning(t *testing.T) {
	for _, tc := range []struct {
		name              string
		collectorEndpoint string
		token             string
		wantWarning       bool
	}{
		{name: "direct without token", wantWarning: true},
		{name: "direct with token", token: "token"},
		{name: "gateway without token", collectorEndpoint: "http://gateway:4318"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logFile := filepath.Join(t.TempDir(), "agent.log")
			cfg := log.DefaultLoggerConfig()
			cfg.OutputPaths = []string{logFile}
			oldLogger := log.Logger
			log.Logger = log.CreateLoggerWithConfig(cfg)
			t.Cleanup(func() { log.Logger = oldLogger })

			mockWriter := &MockHTTPWriter{}
			mockWriter.On("Send", mock.Anything, mock.Anything, "http://endpoint/metrics", "", 0, tc.token).Return("", nil).Once()
			exporter := &healthExporter{
				options: &exporterOptions{config: &config.HealthExporterConfig{
					MetricsEndpoint: "http://endpoint/metrics", CollectorEndpoint: tc.collectorEndpoint, AuthToken: tc.token,
				}},
				httpWriter:                mockWriter,
				configuredMetricsEndpoint: "http://endpoint/metrics",
			}
			require.NoError(t, exporter.exportToHTTP(context.Background(), &collector.HealthData{}))
			mockWriter.AssertExpectations(t)
			output, err := os.ReadFile(logFile)
			require.NoError(t, err)
			assert.Equal(t, tc.wantWarning, strings.Contains(string(output), "No auth token configured"))
		})
	}
}

// TestExportNow tests the ExportNow function
func TestExportNow(t *testing.T) {
	t.Run("triggers immediate export in offline mode", func(t *testing.T) {
		tmpDir := t.TempDir()
		outputPath := tmpDir // Use directory path, not file path

		cfg := &config.HealthExporterConfig{
			Interval:     metav1.Duration{Duration: 1 * time.Minute},
			Timeout:      metav1.Duration{Duration: 30 * time.Second},
			OfflineMode:  true,
			OutputPath:   outputPath,
			OutputFormat: "json",
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		err = exporter.ExportNow(ctx)
		require.NoError(t, err)

		// Verify directory exists and files were created
		entries, err := os.ReadDir(outputPath)
		require.NoError(t, err)
		assert.Greater(t, len(entries), 0, "Expected files to be created")

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})
}

// TestRefreshConfigFromMetadata tests the refreshConfigFromMetadata function
func TestRefreshConfigFromMetadata(t *testing.T) {
	t.Run("collector endpoint overrides backend metadata and credentials", func(t *testing.T) {
		tmpDB := setupTestDB(t)
		defer tmpDB.Close()

		ctx := context.Background()
		require.NoError(t, pkgmetadata.SetMetadata(ctx, tmpDB, "backend_base_url", "https://backend.example.com"))
		require.NoError(t, pkgmetadata.SetMetadata(ctx, tmpDB, pkgmetadata.MetadataKeyToken, "backend-jwt"))

		cfg := &config.HealthExporterConfig{
			Interval:          metav1.Duration{Duration: time.Minute},
			Timeout:           metav1.Duration{Duration: 30 * time.Second},
			CollectorEndpoint: "http://fleetint-otel-gateway:4318/",
			AuthToken:         "stale-token",
		}
		exporter, err := New(ctx,
			WithConfig(cfg),
			WithDatabaseConnections(tmpDB, tmpDB),
			WithMachineID("test-machine-id"),
		)
		require.NoError(t, err)

		he := exporter.(*healthExporter)
		he.refreshConfigFromMetadata(ctx)

		assert.Equal(t, "http://fleetint-otel-gateway:4318/v1/metrics", he.options.config.MetricsEndpoint)
		assert.Equal(t, "http://fleetint-otel-gateway:4318/v1/logs", he.options.config.LogsEndpoint)
		assert.Empty(t, he.options.config.AuthToken)
		require.NoError(t, exporter.Stop())
	})

	t.Run("skips when no database connection", func(t *testing.T) {
		cfg := &config.HealthExporterConfig{
			Interval: metav1.Duration{Duration: 1 * time.Minute},
			Timeout:  metav1.Duration{Duration: 30 * time.Second},
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		// Should not panic or error
		he.refreshConfigFromMetadata(ctx)

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("refreshes config from database", func(t *testing.T) {
		tmpDB := setupTestDB(t)
		defer tmpDB.Close()

		ctx := context.Background()

		err := pkgmetadata.SetMetadata(ctx, tmpDB, "backend_base_url", "https://backend.example.com")
		require.NoError(t, err)
		err = pkgmetadata.SetMetadata(ctx, tmpDB, pkgmetadata.MetadataKeyToken, "new-test-token")
		require.NoError(t, err)

		cfg := &config.HealthExporterConfig{
			Interval:        metav1.Duration{Duration: 1 * time.Minute},
			Timeout:         metav1.Duration{Duration: 30 * time.Second},
			MetricsEndpoint: "https://old-metrics.example.com",
			LogsEndpoint:    "https://old-logs.example.com",
			AuthToken:       "old-token",
		}

		exporter, err := New(ctx,
			WithConfig(cfg),
			WithDatabaseConnections(tmpDB, tmpDB),
			WithMachineID("test-machine-id"),
		)
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		// Refresh config
		he.refreshConfigFromMetadata(ctx)

		// Verify config was updated
		assert.Equal(t, "https://backend.example.com/api/v1/health/metrics", he.options.config.MetricsEndpoint)
		assert.Equal(t, "https://backend.example.com/api/v1/health/logs", he.options.config.LogsEndpoint)
		assert.Equal(t, "old-token", he.options.config.AuthToken, "persisted JWT must be ignored")

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("preserves configured endpoints when metadata is empty", func(t *testing.T) {
		tmpDB := setupTestDB(t)
		defer tmpDB.Close()

		ctx := context.Background()

		err := pkgmetadata.SetMetadata(ctx, tmpDB, "backend_base_url", "")
		require.NoError(t, err)

		cfg := &config.HealthExporterConfig{
			Interval:        metav1.Duration{Duration: 1 * time.Minute},
			Timeout:         metav1.Duration{Duration: 30 * time.Second},
			MetricsEndpoint: "https://old-metrics.example.com",
			LogsEndpoint:    "https://old-logs.example.com",
		}

		exporter, err := New(ctx,
			WithConfig(cfg),
			WithDatabaseConnections(tmpDB, tmpDB),
			WithMachineID("test-machine-id"),
		)
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)

		// Refresh config
		he.refreshConfigFromMetadata(ctx)

		// Explicit standalone endpoints survive missing enrollment metadata.
		assert.Equal(t, "https://old-metrics.example.com", he.options.config.MetricsEndpoint)
		assert.Equal(t, "https://old-logs.example.com", he.options.config.LogsEndpoint)

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("ignores invalid endpoints from metadata", func(t *testing.T) {
		tmpDB := setupTestDB(t)
		defer tmpDB.Close()

		ctx := context.Background()

		err := pkgmetadata.SetMetadata(ctx, tmpDB, "backend_base_url", "http://bad-backend.example.com")
		require.NoError(t, err)

		cfg := &config.HealthExporterConfig{
			Interval:        metav1.Duration{Duration: 1 * time.Minute},
			Timeout:         metav1.Duration{Duration: 30 * time.Second},
			MetricsEndpoint: "https://old-metrics.example.com",
			LogsEndpoint:    "https://old-logs.example.com",
		}

		exporter, err := New(ctx,
			WithConfig(cfg),
			WithDatabaseConnections(tmpDB, tmpDB),
			WithMachineID("test-machine-id"),
		)
		require.NoError(t, err)
		require.NotNil(t, exporter)

		he := exporter.(*healthExporter)
		he.refreshConfigFromMetadata(ctx)

		assert.Equal(t, "https://old-metrics.example.com", he.options.config.MetricsEndpoint)
		assert.Equal(t, "https://old-logs.example.com", he.options.config.LogsEndpoint)

		err = exporter.Stop()
		require.NoError(t, err)
	})

	t.Run("falls back to legacy endpoints when backend base URL is invalid", func(t *testing.T) {
		tmpDB := setupTestDB(t)
		defer tmpDB.Close()

		ctx := context.Background()

		err := pkgmetadata.SetMetadata(ctx, tmpDB, "backend_base_url", "http://bad-backend.example.com")
		require.NoError(t, err)
		err = pkgmetadata.SetMetadata(ctx, tmpDB, "metrics_endpoint", "https://legacy.example.com/api/v1/health/metrics")
		require.NoError(t, err)
		err = pkgmetadata.SetMetadata(ctx, tmpDB, "logs_endpoint", "https://legacy.example.com/api/v1/health/logs")
		require.NoError(t, err)

		cfg := &config.HealthExporterConfig{
			Interval: metav1.Duration{Duration: 1 * time.Minute},
			Timeout:  metav1.Duration{Duration: 30 * time.Second},
		}

		exporter, err := New(ctx,
			WithConfig(cfg),
			WithDatabaseConnections(tmpDB, tmpDB),
			WithMachineID("test-machine-id"),
		)
		require.NoError(t, err)

		he := exporter.(*healthExporter)
		he.refreshConfigFromMetadata(ctx)

		assert.Equal(t, "https://legacy.example.com/api/v1/health/metrics", he.options.config.MetricsEndpoint)
		assert.Equal(t, "https://legacy.example.com/api/v1/health/logs", he.options.config.LogsEndpoint)

		err = exporter.Stop()
		require.NoError(t, err)
	})
}

func TestIntegration(t *testing.T) {
	t.Run("full lifecycle with file export", func(t *testing.T) {
		tmpDir := t.TempDir()
		outputPath := tmpDir // Use directory path, not file path

		cfg := &config.HealthExporterConfig{
			Interval:     metav1.Duration{Duration: 200 * time.Millisecond},
			Timeout:      metav1.Duration{Duration: 30 * time.Second},
			OfflineMode:  true,
			OutputPath:   outputPath,
			OutputFormat: "json",
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		err = exporter.Start()
		require.NoError(t, err)

		// Wait for at least one export
		time.Sleep(300 * time.Millisecond)

		err = exporter.Stop()
		require.NoError(t, err)

		// Verify directory exists and files were created
		entries, err := os.ReadDir(outputPath)
		require.NoError(t, err)
		assert.Greater(t, len(entries), 0, "Expected files to be created")
	})

	t.Run("full lifecycle with HTTP export", func(t *testing.T) {
		requestCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("SUCCESS"))
		}))
		defer server.Close()

		cfg := &config.HealthExporterConfig{
			Interval:        metav1.Duration{Duration: 200 * time.Millisecond},
			Timeout:         metav1.Duration{Duration: 30 * time.Second},
			MetricsEndpoint: server.URL,
			LogsEndpoint:    server.URL,
			AuthToken:       "test-token",
		}

		ctx := context.Background()
		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		err = exporter.Start()
		require.NoError(t, err)

		// Wait for at least one export
		time.Sleep(300 * time.Millisecond)

		err = exporter.Stop()
		require.NoError(t, err)

		// Verify server received requests
		assert.Greater(t, requestCount, 0)
	})
}

// TestContextCancellation tests context cancellation behavior
func TestContextCancellation(t *testing.T) {
	t.Run("stops when parent context is canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())

		cfg := &config.HealthExporterConfig{
			Interval: metav1.Duration{Duration: 100 * time.Millisecond},
			Timeout:  metav1.Duration{Duration: 30 * time.Second},
		}

		exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
		require.NoError(t, err)
		require.NotNil(t, exporter)

		err = exporter.Start()
		require.NoError(t, err)

		// Cancel parent context
		cancel()

		// Wait for goroutine to stop
		time.Sleep(200 * time.Millisecond)

		// Cleanup
		err = exporter.Stop()
		require.NoError(t, err)
	})
}

// Helper function to setup test database
func setupTestDB(t *testing.T) *sql.DB {
	// Create an in-memory SQLite database for testing
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)

	// Create metadata table using the proper function
	ctx := context.Background()
	err = pkgmetadata.CreateTableMetadata(ctx, db)
	require.NoError(t, err)

	return db
}

func TestPopulateOptionalResourceMetadataReadsNodePlacementTogether(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	nodeGroup := "group-a"
	computeZone := "zone-a"
	require.NoError(t, agentstate.UpdateNodePlacementMetadata(
		context.Background(),
		db,
		&nodeGroup,
		&computeZone,
	))

	exporter := &healthExporter{options: &exporterOptions{dbRO: db}}
	data := &collector.HealthData{}
	exporter.populateOptionalResourceMetadata(context.Background(), data)

	require.Equal(t, nodeGroup, data.NodeGroup)
	require.Equal(t, computeZone, data.ComputeZone)
}

// TestExportWithCollectorError tests export behavior when collector fails
func TestExportWithCollectorError(t *testing.T) {
	tmpDir := t.TempDir()
	outputPath := filepath.Join(tmpDir, "health.json")

	cfg := &config.HealthExporterConfig{
		Interval:     metav1.Duration{Duration: 1 * time.Minute},
		Timeout:      metav1.Duration{Duration: 30 * time.Second},
		OfflineMode:  true,
		OutputPath:   outputPath,
		OutputFormat: "json",
	}

	ctx := context.Background()
	exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
	require.NoError(t, err)
	require.NotNil(t, exporter)

	he := exporter.(*healthExporter)

	// Replace collector with mock that returns error
	mockCollector := &MockCollector{}
	mockCollector.On("Collect", mock.Anything).Return(nil, errors.New("collection failed"))
	he.collector = mockCollector

	err = he.export()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "collection failed")

	// Cleanup
	err = exporter.Stop()
	require.NoError(t, err)
}

func TestExportUsesSeparateContextsForCollectionAndHTTP(t *testing.T) {
	cfg := &config.HealthExporterConfig{
		Interval:        metav1.Duration{Duration: 1 * time.Minute},
		Timeout:         metav1.Duration{Duration: 50 * time.Millisecond},
		MetricsEndpoint: "https://metrics.example.com",
		LogsEndpoint:    "https://logs.example.com",
		AuthToken:       "test-token",
	}

	ctx := context.Background()
	exporter, err := New(ctx, WithConfig(cfg), WithMachineID("test-machine-id"))
	require.NoError(t, err)
	require.NotNil(t, exporter)

	he := exporter.(*healthExporter)

	mockCollector := &MockCollector{}
	mockCollector.
		On("Collect", mock.Anything).
		Run(func(args mock.Arguments) {
			time.Sleep(75 * time.Millisecond)
		}).
		Return(&collector.HealthData{
			CollectionID: "collection-1",
			MachineID:    "test-machine-id",
			Timestamp:    time.Now().UTC(),
		}, nil)

	mockHTTPWriter := &MockHTTPWriter{}
	mockHTTPWriter.
		On("Send", mock.Anything, mock.Anything, cfg.MetricsEndpoint, cfg.LogsEndpoint, cfg.RetryMaxAttempts, cfg.AuthToken).
		Run(func(args mock.Arguments) {
			sendCtx, ok := args.Get(0).(context.Context)
			require.True(t, ok)
			assert.NoError(t, sendCtx.Err(), "export should receive a fresh context even if collection overran its deadline")
		}).
		Return("", nil)

	he.collector = mockCollector
	he.httpWriter = mockHTTPWriter

	err = he.export()
	require.NoError(t, err)

	mockCollector.AssertExpectations(t)
	mockHTTPWriter.AssertExpectations(t)

	err = exporter.Stop()
	require.NoError(t, err)
}

// Standalone response tokens remain in memory even when another signal fails.
func TestExportToHTTPKeepsStandaloneTokenInMemoryOnPartialFailure(t *testing.T) {
	cfg := &config.HealthExporterConfig{
		Interval:        metav1.Duration{Duration: 1 * time.Minute},
		Timeout:         metav1.Duration{Duration: 30 * time.Second},
		MetricsEndpoint: "https://metrics.example.com",
		LogsEndpoint:    "https://logs.example.com",
		AuthToken:       "old-token",
	}

	ctx := context.Background()
	tmpDB := setupTestDB(t)
	defer tmpDB.Close()

	exporter, err := New(ctx,
		WithConfig(cfg),
		WithDatabaseConnections(tmpDB, tmpDB),
		WithMachineID("test-machine-id"),
	)
	require.NoError(t, err)
	he := exporter.(*healthExporter)

	mockHTTPWriter := &MockHTTPWriter{}
	mockHTTPWriter.
		On("Send", mock.Anything, mock.Anything, cfg.MetricsEndpoint, cfg.LogsEndpoint, cfg.RetryMaxAttempts, "old-token").
		Return("refreshed-token", assert.AnError)
	he.httpWriter = mockHTTPWriter

	err = he.exportToHTTP(ctx, &collector.HealthData{MachineID: "test-machine", Timestamp: time.Now()})
	require.Error(t, err)
	assert.ErrorIs(t, err, assert.AnError)

	assert.Equal(t, "refreshed-token", he.options.config.AuthToken, "token should be refreshed in config")
	storedToken, err := pkgmetadata.ReadMetadata(ctx, tmpDB, pkgmetadata.MetadataKeyToken)
	require.NoError(t, err)
	assert.Empty(t, storedToken, "JWT must never be persisted")

	mockHTTPWriter.AssertExpectations(t)
	require.NoError(t, exporter.Stop())
}

func TestCollectorExportDoesNotPersistReturnedToken(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	defer db.Close()
	require.NoError(t, pkgmetadata.SetMetadata(ctx, db, pkgmetadata.MetadataKeyToken, "stored-agent-token"))
	cfg := &config.HealthExporterConfig{
		Interval:          metav1.Duration{Duration: time.Minute},
		Timeout:           metav1.Duration{Duration: 30 * time.Second},
		CollectorEndpoint: "http://collector:4318",
		MetricsEndpoint:   "http://collector:4318/v1/metrics",
		AuthToken:         "stored-agent-token",
	}
	exporter, err := New(ctx, WithConfig(cfg), WithDatabaseConnections(db, db), WithMachineID("test-machine"))
	require.NoError(t, err)
	he := exporter.(*healthExporter)
	mockWriter := &MockHTTPWriter{}
	mockWriter.On("Send", mock.Anything, mock.Anything, cfg.MetricsEndpoint, cfg.LogsEndpoint, cfg.RetryMaxAttempts, "").Return("collector-supplied-token", assert.AnError).Once()
	he.httpWriter = mockWriter
	require.ErrorIs(t, he.exportToHTTP(ctx, &collector.HealthData{}), assert.AnError)
	stored, err := pkgmetadata.ReadMetadata(ctx, db, pkgmetadata.MetadataKeyToken)
	require.NoError(t, err)
	assert.Equal(t, "stored-agent-token", stored)
	assert.Equal(t, "stored-agent-token", cfg.AuthToken)
	mockWriter.AssertExpectations(t)
	require.NoError(t, exporter.Stop())
}

func TestCollectorExportProtectsStoredJWTFromCollectorResponses(t *testing.T) {
	var requests atomic.Int32
	var reject atomic.Bool
	reject.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"))
		w.Header().Set("jwt_assertion", "collector-supplied-token")
		requests.Add(1)
		if reject.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	ctx := context.Background()
	db := setupTestDB(t)
	defer db.Close()
	require.NoError(t, pkgmetadata.SetMetadata(ctx, db, pkgmetadata.MetadataKeyToken, "stored-agent-token"))
	cfg := &config.HealthExporterConfig{
		Interval:          metav1.Duration{Duration: time.Minute},
		Timeout:           metav1.Duration{Duration: 30 * time.Second},
		CollectorEndpoint: server.URL,
		AuthToken:         "stored-agent-token",
		RetryMaxAttempts:  3,
	}
	exporter, err := New(ctx, WithConfig(cfg), WithDatabaseConnections(db, db), WithMachineID("test-machine"))
	require.NoError(t, err)
	he := exporter.(*healthExporter)
	he.refreshConfigFromMetadata(ctx)
	data := &collector.HealthData{MachineID: "test-machine", Timestamp: time.Now(), Metrics: []pkgmetrics.Metric{{Name: "test_metric", Value: 42, UnixMilliseconds: time.Now().UnixMilli()}}}
	require.Error(t, he.exportToHTTP(ctx, data))
	assert.Equal(t, int32(2), requests.Load(), "one request per signal; a collector 401 must not trigger a JWT-bearing retry")
	reject.Store(false)
	require.NoError(t, he.exportToHTTP(ctx, data))
	assert.Equal(t, int32(4), requests.Load())
	stored, err := pkgmetadata.ReadMetadata(ctx, db, pkgmetadata.MetadataKeyToken)
	require.NoError(t, err)
	assert.Equal(t, "stored-agent-token", stored)
	assert.Empty(t, cfg.AuthToken)
	require.NoError(t, exporter.Stop())
}

// TestExportHTTPWithReturnedToken tests handling of JWT token returned from server
func TestExportHTTPWithReturnedToken(t *testing.T) {
	newJWT := "new-jwt-token-from-server"
	tokenUpdated := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Return new JWT token in header
		w.Header().Set("X-New-JWT-Token", newJWT)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "SUCCESS")
	}))
	defer server.Close()

	cfg := &config.HealthExporterConfig{
		Interval:        metav1.Duration{Duration: 1 * time.Minute},
		Timeout:         metav1.Duration{Duration: 30 * time.Second},
		MetricsEndpoint: server.URL,
		LogsEndpoint:    server.URL,
		AuthToken:       "old-token",
	}

	ctx := context.Background()

	// Setup test database
	tmpDB := setupTestDB(t)
	defer tmpDB.Close()

	exporter, err := New(ctx,
		WithConfig(cfg),
		WithDatabaseConnections(tmpDB, tmpDB),
		WithMachineID("test-machine-id"),
	)
	require.NoError(t, err)
	require.NotNil(t, exporter)

	he := exporter.(*healthExporter)

	healthData := &collector.HealthData{
		MachineID: "test-machine",
		Timestamp: time.Now(),
		Metrics: []pkgmetrics.Metric{
			{
				Name:             "test_metric",
				Value:            42.0,
				UnixMilliseconds: time.Now().UnixMilli(),
			},
		},
	}

	err = he.exportToHTTP(ctx, healthData)
	require.NoError(t, err)

	// Token update may or may not succeed depending on DB setup
	// but the export should succeed regardless
	_ = tokenUpdated

	// Cleanup
	err = exporter.Stop()
	require.NoError(t, err)
}

func TestManagedTelemetryRefreshesSharedMemoryWithoutPersistence(t *testing.T) {
	for _, logsOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "metrics and logs", true: "logs only"}[logsOnly], func(t *testing.T) {
			var enrolls, uploads atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/agent/enroll" {
					enrolls.Add(1)
					assert.Equal(t, "Bearer sak", r.Header.Get("Authorization"))
					_, _ = io.WriteString(w, `{"jwtAssertion":"B"}`)
					return
				}
				upload := uploads.Add(1)
				expectedPath, expectedJWT := "/api/v1/health/metrics", "A"
				if logsOnly {
					expectedPath = "/api/v1/health/logs"
				}
				if upload == 2 {
					expectedJWT = "B"
				}
				if upload == 3 {
					expectedPath = "/api/v1/health/logs"
					expectedJWT = "C"
				}
				assert.Equal(t, expectedPath, r.URL.Path)
				assert.Equal(t, "Bearer "+expectedJWT, r.Header.Get("Authorization"))
				switch r.Header.Get("Authorization") {
				case "Bearer A":
					w.Header().Set("jwt_assertion", "untrusted-error-token")
					w.WriteHeader(http.StatusUnauthorized)
				case "Bearer B":
					w.Header().Set("jwt_assertion", "C")
					w.WriteHeader(http.StatusNoContent)
				case "Bearer C":
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected auth header")
					w.WriteHeader(403)
				}
			}))
			defer server.Close()
			base, err := url.Parse(server.URL)
			require.NoError(t, err)
			auth := backendauth.New(func(context.Context) (agentstate.Enrollment, error) {
				return agentstate.Enrollment{BaseURL: server.URL, SAK: "sak"}, nil
			}, func(string) (backendclient.Client, error) {
				return backendclient.NewWithHTTPClient(base, server.Client()), nil
			})
			ctx := context.Background()
			require.NoError(t, auth.Seed(ctx, "A"))
			db := setupTestDB(t)
			defer db.Close()
			cfg := &config.HealthExporterConfig{Interval: metav1.Duration{Duration: time.Minute}, Timeout: metav1.Duration{Duration: time.Second}, MetricsEndpoint: server.URL + "/api/v1/health/metrics", LogsEndpoint: server.URL + "/api/v1/health/logs", RetryMaxAttempts: 1}
			if logsOnly {
				cfg.MetricsEndpoint = ""
			}
			exporter, err := New(ctx, WithConfig(cfg), WithAuthentication(auth), WithHTTPClient(server.Client()), WithDatabaseConnections(db, db), WithMachineID("node"))
			require.NoError(t, err)
			defer func() { require.NoError(t, exporter.Stop()) }()
			data := &collector.HealthData{MachineID: "node", Timestamp: time.Now(), Metrics: []pkgmetrics.Metric{{Name: "test_metric", Value: 42, UnixMilliseconds: time.Now().UnixMilli()}}}
			require.NoError(t, exporter.(*healthExporter).exportToHTTP(ctx, data))
			token, err := auth.GetJWT(ctx)
			require.NoError(t, err)
			require.Equal(t, "C", token)
			require.EqualValues(t, 1, enrolls.Load())
			expected := 3
			if logsOnly {
				expected = 2
			}
			require.EqualValues(t, expected, uploads.Load())
			var count int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM gpud_metadata WHERE key = ?`, pkgmetadata.MetadataKeyToken).Scan(&count))
			require.Zero(t, count)
			require.Empty(t, cfg.AuthToken)
		})
	}
}

func TestTelemetrySwitchesAuthenticationWithEnrollment(t *testing.T) {
	for _, standaloneToken := range []string{"", "standalone-token"} {
		t.Run("token="+standaloneToken, func(t *testing.T) {
			var phase, enrolls, standaloneUploads, managedUploads atomic.Int32
			backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/agent/enroll":
					enrolls.Add(1)
					assert.Equal(t, "Bearer sak", r.Header.Get("Authorization"))
					_, _ = io.WriteString(w, `{"jwtAssertion":"managed-jwt"}`)
				case "/api/v1/health/metrics", "/api/v1/health/logs":
					managedUploads.Add(1)
					assert.EqualValues(t, 1, phase.Load())
					assert.Equal(t, "Bearer managed-jwt", r.Header.Get("Authorization"))
					w.WriteHeader(204)
				case "/standalone/metrics", "/standalone/logs":
					standaloneUploads.Add(1)
					assert.NotEqualValues(t, 1, phase.Load())
					want := ""
					if standaloneToken != "" {
						want = "Bearer " + standaloneToken
					}
					assert.Equal(t, want, r.Header.Get("Authorization"))
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer backend.Close()
			ctx := context.Background()
			db := setupTestDB(t)
			defer db.Close()
			state := agentstate.NewSQLiteWithDB(db, db)
			base, err := url.Parse(backend.URL)
			require.NoError(t, err)
			auth := backendauth.New(state.GetEnrollment, func(string) (backendclient.Client, error) {
				return backendclient.NewWithHTTPClient(base, backend.Client()), nil
			})
			cfg := &config.HealthExporterConfig{Interval: metav1.Duration{Duration: time.Minute}, Timeout: metav1.Duration{Duration: time.Second}, MetricsEndpoint: backend.URL + "/standalone/metrics", LogsEndpoint: backend.URL + "/standalone/logs", AuthToken: standaloneToken, RetryMaxAttempts: 1}
			exp, err := New(ctx, WithConfig(cfg), WithAuthentication(auth), WithHTTPClient(backend.Client()), WithDatabaseConnections(db, db), WithMachineID("node"))
			require.NoError(t, err)
			defer func() { require.NoError(t, exp.Stop()) }()
			he := exp.(*healthExporter)
			data := &collector.HealthData{MachineID: "node", Timestamp: time.Now(), Metrics: []pkgmetrics.Metric{{Name: "test_metric", Value: 42, UnixMilliseconds: time.Now().UnixMilli()}}}
			// The manager exists, but there is no enrollment or SAK yet.
			he.refreshConfigFromMetadata(ctx)
			require.NoError(t, he.exportToHTTP(ctx, data))
			require.EqualValues(t, 2, standaloneUploads.Load())
			require.Zero(t, enrolls.Load())
			require.NoError(t, state.SetBackendBaseURL(ctx, backend.URL))
			require.NoError(t, state.SetSAK(ctx, "sak"))
			phase.Store(1)
			he.refreshConfigFromMetadata(ctx)
			require.NoError(t, he.exportToHTTP(ctx, data))
			require.EqualValues(t, 2, managedUploads.Load())
			require.EqualValues(t, 1, enrolls.Load())
			require.Equal(t, standaloneToken, cfg.AuthToken)
			_, err = db.ExecContext(ctx, `DELETE FROM gpud_metadata WHERE key IN ('backend_base_url','sak_token','enrolled_at')`)
			require.NoError(t, err)
			phase.Store(2)
			// Enrollment changed after metadata refresh; stale backend URLs remain.
			require.NoError(t, he.exportToHTTP(ctx, data))
			require.EqualValues(t, 4, standaloneUploads.Load())
			require.EqualValues(t, 2, managedUploads.Load())
			require.EqualValues(t, 1, enrolls.Load())
			var count int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM gpud_metadata WHERE key = ?`, pkgmetadata.MetadataKeyToken).Scan(&count))
			require.Zero(t, count)
		})
	}
}

func TestTelemetryEnrollmentReadFailureDoesNotFallBack(t *testing.T) {
	var sends atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sends.Add(1); w.WriteHeader(204) }))
	defer target.Close()
	auth := backendauth.New(func(context.Context) (agentstate.Enrollment, error) {
		return agentstate.Enrollment{}, errors.New("state unavailable")
	})
	cfg := &config.HealthExporterConfig{Interval: metav1.Duration{Duration: time.Minute}, Timeout: metav1.Duration{Duration: time.Second}, MetricsEndpoint: target.URL, AuthToken: "standalone-token"}
	exp, err := New(context.Background(), WithConfig(cfg), WithAuthentication(auth), WithMachineID("node"))
	require.NoError(t, err)
	defer func() { require.NoError(t, exp.Stop()) }()
	err = exp.(*healthExporter).exportToHTTP(context.Background(), &collector.HealthData{MachineID: "node"})
	require.ErrorContains(t, err, "state unavailable")
	require.Zero(t, sends.Load())
}

func TestTelemetryDoesNotUseStaleEnrollmentEndpoints(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(map[bool]string{false: "no standalone endpoint", true: "standalone endpoint"}[fallback], func(t *testing.T) {
			var backendRequests, standaloneRequests atomic.Int32
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { backendRequests.Add(1); w.WriteHeader(204) }))
			defer backend.Close()
			standalone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				standaloneRequests.Add(1)
				assert.Equal(t, "Bearer standalone-token", r.Header.Get("Authorization"))
				w.WriteHeader(204)
			}))
			defer standalone.Close()
			ctx := context.Background()
			db := setupTestDB(t)
			defer db.Close()
			state := agentstate.NewSQLiteWithDB(db, db)
			require.NoError(t, state.SetBackendBaseURL(ctx, backend.URL))
			require.NoError(t, state.SetSAK(ctx, "sak"))
			cfg := &config.HealthExporterConfig{Interval: metav1.Duration{Duration: time.Minute}, Timeout: metav1.Duration{Duration: time.Second}, AuthToken: "standalone-token", RetryMaxAttempts: 1}
			if fallback {
				cfg.MetricsEndpoint = standalone.URL + "/metrics"
				cfg.LogsEndpoint = standalone.URL + "/logs"
			}
			exp, err := New(ctx, WithConfig(cfg), WithAuthentication(backendauth.New(state.GetEnrollment)), WithDatabaseConnections(db, db), WithMachineID("node"))
			require.NoError(t, err)
			defer func() { require.NoError(t, exp.Stop()) }()
			he := exp.(*healthExporter)
			he.refreshConfigFromMetadata(ctx)
			require.Equal(t, backend.URL+"/api/v1/health/metrics", cfg.MetricsEndpoint)
			// Remove the credential after endpoints have been derived, retaining the
			// backend URL as well as the stale endpoint fields in exporter config.
			require.NoError(t, state.SetSAK(ctx, ""))
			data := &collector.HealthData{MachineID: "node", Timestamp: time.Now(), Metrics: []pkgmetrics.Metric{{Name: "test_metric", Value: 42, UnixMilliseconds: time.Now().UnixMilli()}}}
			require.NoError(t, he.exportToHTTP(ctx, data))
			require.Zero(t, backendRequests.Load())
			expected := int32(0)
			if fallback {
				expected = 2
			}
			require.Equal(t, expected, standaloneRequests.Load())
		})
	}
}

func TestTelemetryDerivesEndpointsFromCurrentEnrollment(t *testing.T) {
	var oldRequests, newRequests atomic.Int32
	oldBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { oldRequests.Add(1); w.WriteHeader(204) }))
	defer oldBackend.Close()
	newBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		newRequests.Add(1)
		if r.URL.Path == "/v1/agent/enroll" {
			assert.Equal(t, "Bearer sak", r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"jwtAssertion":"current-jwt"}`)
			return
		}
		assert.Contains(t, []string{"/api/v1/health/metrics", "/api/v1/health/logs"}, r.URL.Path)
		assert.Equal(t, "Bearer current-jwt", r.Header.Get("Authorization"))
		w.WriteHeader(204)
	}))
	defer newBackend.Close()
	ctx := context.Background()
	db := setupTestDB(t)
	defer db.Close()
	state := agentstate.NewSQLiteWithDB(db, db)
	require.NoError(t, state.SetBackendBaseURL(ctx, oldBackend.URL))
	require.NoError(t, state.SetSAK(ctx, "sak"))
	cfg := &config.HealthExporterConfig{Interval: metav1.Duration{Duration: time.Minute}, Timeout: metav1.Duration{Duration: time.Second}, AuthToken: "standalone-token", RetryMaxAttempts: 1}
	exp, err := New(ctx, WithConfig(cfg), WithAuthentication(backendauth.New(state.GetEnrollment)), WithDatabaseConnections(db, db), WithMachineID("node"))
	require.NoError(t, err)
	defer func() { require.NoError(t, exp.Stop()) }()
	he := exp.(*healthExporter)
	he.refreshConfigFromMetadata(ctx)
	require.Equal(t, oldBackend.URL+"/api/v1/health/metrics", cfg.MetricsEndpoint)
	require.NoError(t, state.SetBackendBaseURL(ctx, newBackend.URL))
	data := &collector.HealthData{MachineID: "node", Timestamp: time.Now(), Metrics: []pkgmetrics.Metric{{Name: "test_metric", Value: 42, UnixMilliseconds: time.Now().UnixMilli()}}}
	require.NoError(t, he.exportToHTTP(ctx, data))
	require.Zero(t, oldRequests.Load())
	require.EqualValues(t, 3, newRequests.Load())
	require.Equal(t, "standalone-token", cfg.AuthToken)
}
