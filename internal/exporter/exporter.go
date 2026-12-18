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

// Package healthexporter provides functionality to export health data from local SQLite
// to a global health endpoint for centralized monitoring and long-term storage using OTLP format.
//
// This package follows Go best practices with separated concerns:
// - collector: Data collection from various sources
// - converter: Conversion to different formats (OTLP, CSV)
// - writer: Output to files or HTTP endpoints
package exporter

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	pkgmetadata "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metadata"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/endpoint"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/exporter/collector"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/exporter/converter"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/exporter/writer"
)

// Ensure healthExporter implements the Exporter interface
var _ Exporter = (*healthExporter)(nil)

// healthExporter implements the Exporter interface with improved architecture
type healthExporter struct {
	ctx                       context.Context
	cancel                    context.CancelFunc
	options                   *exporterOptions
	collector                 collector.Collector
	fileWriter                writer.FileWriter
	httpWriter                writer.HTTPWriter
	managedHTTPWriter         writer.HTTPWriter
	configuredMetricsEndpoint string
	configuredLogsEndpoint    string

	// Last export timestamp for tracking
	lastExport time.Time
}

// New creates a new health exporter instance using functional options
func New(ctx context.Context, opts ...ExporterOption) (Exporter, error) {
	cctx, cancel := context.WithCancel(ctx)

	// Apply options
	options := &exporterOptions{}
	for _, opt := range opts {
		if err := opt(options); err != nil {
			cancel()
			return nil, fmt.Errorf("failed to apply option: %w", err)
		}
	}

	// Validate and set defaults
	if err := options.validate(); err != nil {
		cancel()
		return nil, fmt.Errorf("invalid options: %w", err)
	}
	options.setDefaults()

	dataCollector := collector.New(
		options.config,
		options.metricsStore,
		options.eventStore,
		options.componentsRegistry,
		options.machineID,
		collector.WithDCGM(options.dcgmInstance),
	)

	otlpConverter := converter.NewOTLPConverter()
	csvConverter := converter.NewCSVConverter()

	fileWriter := writer.NewFileWriter(otlpConverter, csvConverter)
	collectorMode := strings.TrimRight(options.config.CollectorEndpoint, "/") != ""
	var httpWriter writer.HTTPWriter
	if collectorMode {
		httpWriter = writer.NewCollectorHTTPWriter(options.httpClient, otlpConverter)
	} else {
		httpWriter = writer.NewHTTPWriter(options.httpClient, otlpConverter)
	}

	exporter := &healthExporter{
		ctx:                       cctx,
		cancel:                    cancel,
		options:                   options,
		collector:                 dataCollector,
		fileWriter:                fileWriter,
		httpWriter:                httpWriter,
		configuredMetricsEndpoint: options.config.MetricsEndpoint,
		configuredLogsEndpoint:    options.config.LogsEndpoint,
	}
	if !collectorMode && options.auth != nil {
		exporter.managedHTTPWriter = writer.NewManagedHTTPWriter(options.auth.HTTPClient(options.httpClient), otlpConverter)
	}

	return exporter, nil
}

// Start begins the periodic export process
func (e *healthExporter) Start() error {
	if e.options.config.Interval.Duration <= 0 {
		log.Logger.Debug("health exporter: no interval configured, skipping")
		return nil
	}

	log.Logger.Infow("Starting health exporter")

	// In offline mode, emit one export immediately so short runs don't exit
	// before the first ticker cycle and leave an empty output directory.
	if e.options.config.OfflineMode {
		if err := e.export(); err != nil {
			log.Logger.Errorw("Initial offline export failed", "error", err)
		} else {
			e.lastExport = time.Now().UTC()
		}
	}

	// Start the health export ticker
	go func() {
		ticker := time.NewTicker(e.options.config.Interval.Duration)
		defer ticker.Stop()

		for {
			select {
			case <-e.ctx.Done():
				log.Logger.Infow("Context done, stopping periodic export")
				return
			case <-ticker.C:
				if err := e.export(); err != nil {
					log.Logger.Errorw("Export failed", "error", err)
				} else {
					e.lastExport = time.Now().UTC()
				}
			}
		}
	}()

	return nil
}

// Stop gracefully shuts down the exporter
func (e *healthExporter) Stop() error {
	log.Logger.Infow("Stopping health exporter")
	e.cancel()
	return nil
}

// ExportNow triggers an immediate export
func (e *healthExporter) ExportNow(ctx context.Context) error {
	return e.export()
}

// export performs the actual data export operation
func (e *healthExporter) export() error {
	log.Logger.Infow("Starting health export")
	collectionCtx, cancelCollection := context.WithTimeout(e.ctx, e.options.timeout)
	defer cancelCollection()

	// Refresh configuration from metadata on every export
	// If the endpoints/auth token are not empty, export will continue
	// If the endpoints/auth token are empty, exportHTTP will skip
	e.refreshConfigFromMetadata(collectionCtx)

	// Collect health data
	healthData, err := e.collector.Collect(collectionCtx)
	if err != nil {
		return fmt.Errorf("collection failed: %w", err)
	}
	e.populateOptionalResourceMetadata(collectionCtx, healthData)

	// Export data based on mode
	if e.options.config.OfflineMode {
		return e.exportToFile(healthData)
	} else {
		exportCtx, cancelExport := context.WithTimeout(e.ctx, e.options.timeout)
		defer cancelExport()
		return e.exportToHTTP(exportCtx, healthData)
	}
}

func (e *healthExporter) populateOptionalResourceMetadata(ctx context.Context, data *collector.HealthData) {
	if data == nil || e.options.dbRO == nil {
		return
	}

	nodeGroup, _, computeZone, _, err := agentstate.ReadNodePlacementMetadata(ctx, e.options.dbRO)
	if err != nil {
		log.Logger.Debugw("node placement metadata not available for telemetry resource", "error", err)
		return
	}
	data.NodeGroup = nodeGroup
	data.ComputeZone = computeZone
}

// exportToFile writes health data to files
func (e *healthExporter) exportToFile(data *collector.HealthData) error {
	outputFormat := e.options.config.OutputFormat
	if outputFormat == "" {
		outputFormat = "json"
	}

	switch outputFormat {
	case "csv":
		if err := e.fileWriter.WriteCSV(data, e.options.config.OutputPath); err != nil {
			return fmt.Errorf("failed to write CSV file: %w", err)
		}
	case "json":
		if err := e.fileWriter.WriteJSON(data, e.options.config.OutputPath); err != nil {
			return fmt.Errorf("failed to write JSON file: %w", err)
		}
	default:
		return fmt.Errorf("unsupported output format: %s", outputFormat)
	}

	// Log the timestamp of the export on successful export
	log.Logger.Infow("Successfully exported health data to file", "timestamp", time.Now().UTC())
	return nil
}

// exportToHTTP sends health data via HTTP
func (e *healthExporter) exportToHTTP(ctx context.Context, data *collector.HealthData) error {
	collectorMode := strings.TrimRight(e.options.config.CollectorEndpoint, "/") != ""
	httpWriter := e.httpWriter
	managed := false
	// Plain HTTP may use only the explicitly configured standalone destinations,
	// never URLs populated by an earlier enrollment metadata read.
	metricsEndpoint, logsEndpoint := e.configuredMetricsEndpoint, e.configuredLogsEndpoint
	if collectorMode {
		metricsEndpoint, logsEndpoint = e.options.config.MetricsEndpoint, e.options.config.LogsEndpoint
	} else if e.options.auth != nil {
		baseURL, enrolled, err := e.options.auth.BackendBaseURL(ctx)
		if err != nil {
			return fmt.Errorf("read telemetry enrollment: %w", err)
		}
		managed = enrolled
		if managed {
			httpWriter = e.managedHTTPWriter
			base, err := endpoint.ValidateBackendEndpoint(baseURL)
			if err != nil {
				return fmt.Errorf("validate telemetry backend: %w", err)
			}
			metricsEndpoint, logsEndpoint = "", ""
			// Preserve which signals are enabled, but derive their destinations from
			// the same snapshot that selected managed authentication.
			if e.options.config.MetricsEndpoint != "" {
				metricsEndpoint, err = endpoint.JoinPath(base, "api", "v1", "health", "metrics")
				if err != nil {
					return fmt.Errorf("derive metrics endpoint: %w", err)
				}
			}
			if e.options.config.LogsEndpoint != "" {
				logsEndpoint, err = endpoint.JoinPath(base, "api", "v1", "health", "logs")
				if err != nil {
					return fmt.Errorf("derive logs endpoint: %w", err)
				}
			}
		}
	}
	if metricsEndpoint == "" && logsEndpoint == "" {
		log.Logger.Infow("No endpoints configured, skipping HTTP export")
		return nil
	}
	if e.options.config.AuthToken == "" && !collectorMode && !managed {
		log.Logger.Warnw("No auth token configured, exporting without authentication")
	}

	authToken := e.options.config.AuthToken
	if collectorMode || managed {
		authToken = ""
	}
	newToken, sendErr := httpWriter.Send(ctx, data, metricsEndpoint, logsEndpoint, e.options.config.RetryMaxAttempts, authToken)

	// Explicit standalone tokens may rotate in memory. Enrolled requests use
	// the shared manager's transport and never copy JWTs into config or SQLite.
	if !collectorMode && !managed && newToken != "" {
		e.options.config.AuthToken = newToken
	}

	if sendErr != nil {
		return fmt.Errorf("failed to send data: %w", sendErr)
	}

	// Log the timestamp of the export on successful export - this won't be logged if not enrolled
	log.Logger.Infow("Successfully exported health data to", "timestamp", time.Now().UTC())

	return nil
}

// refreshConfigFromMetadata updates the exporter configuration from metadata table
func (e *healthExporter) refreshConfigFromMetadata(ctx context.Context) {
	// Collector mode is explicit runtime configuration and must take precedence
	// over enrollment metadata, which points directly at the backend.
	if collectorEndpoint := strings.TrimRight(e.options.config.CollectorEndpoint, "/"); collectorEndpoint != "" {
		e.options.config.MetricsEndpoint = collectorEndpoint + "/v1/metrics"
		e.options.config.LogsEndpoint = collectorEndpoint + "/v1/logs"
		// Authentication to the backend is owned by the gateway. Do not forward
		// a node JWT to the cluster-local collector.
		e.options.config.AuthToken = ""
		return
	}

	// Use the passed database connection instead of opening a new one
	if e.options.dbRO == nil {
		log.Logger.Debugw("no database connection available for metadata refresh")
		return
	}

	metricsEndpoint := ""
	logsEndpoint := ""
	baseURL, err := pkgmetadata.ReadMetadata(ctx, e.options.dbRO, "backend_base_url")
	if err != nil {
		log.Logger.Errorw("failed to read backend base URL from metadata", "error", err)
		baseURL = ""
	}
	if baseURL != "" {
		validated, validateErr := endpoint.ValidateBackendEndpoint(baseURL)
		if validateErr != nil {
			log.Logger.Errorw("ignoring invalid backend base URL from metadata", "error", validateErr)
			metricsEndpoint = e.readValidatedEndpoint(ctx, "metrics_endpoint")
			logsEndpoint = e.readValidatedEndpoint(ctx, "logs_endpoint")
		} else {
			if joined, joinErr := endpoint.JoinPath(validated, "api", "v1", "health", "metrics"); joinErr == nil {
				metricsEndpoint = joined
			} else {
				log.Logger.Errorw("failed to derive metrics endpoint from backend base URL", "error", joinErr)
				metricsEndpoint = e.readValidatedEndpoint(ctx, "metrics_endpoint")
			}
			if joined, joinErr := endpoint.JoinPath(validated, "api", "v1", "health", "logs"); joinErr == nil {
				logsEndpoint = joined
			} else {
				log.Logger.Errorw("failed to derive logs endpoint from backend base URL", "error", joinErr)
				logsEndpoint = e.readValidatedEndpoint(ctx, "logs_endpoint")
			}
		}
	} else {
		metricsEndpoint = e.readValidatedEndpoint(ctx, "metrics_endpoint")
		logsEndpoint = e.readValidatedEndpoint(ctx, "logs_endpoint")
	}

	// Restore explicit standalone endpoints when enrollment metadata is absent,
	// including after unenrollment. Never retain derived backend URLs as fallback.
	if metricsEndpoint == "" {
		metricsEndpoint = e.configuredMetricsEndpoint
	}
	if logsEndpoint == "" {
		logsEndpoint = e.configuredLogsEndpoint
	}

	{
		if e.options.config.MetricsEndpoint != metricsEndpoint {
			e.options.config.MetricsEndpoint = metricsEndpoint
			if metricsEndpoint == "" {
				log.Logger.Infow("cleared metrics endpoint from metadata")
			} else {
				log.Logger.Infow("updated metrics endpoint from metadata", "metrics_endpoint", metricsEndpoint)
			}
		}
	}

	{
		if e.options.config.LogsEndpoint != logsEndpoint {
			e.options.config.LogsEndpoint = logsEndpoint
			if logsEndpoint == "" {
				log.Logger.Infow("cleared logs endpoint from metadata")
			} else {
				log.Logger.Infow("updated logs endpoint from metadata", "logs_endpoint", logsEndpoint)
			}
		}
	}

	// Authentication is owned by the shared manager, never metadata's old JWT.
}

func (e *healthExporter) readValidatedEndpoint(ctx context.Context, key string) string {
	value, err := pkgmetadata.ReadMetadata(ctx, e.options.dbRO, key)
	if err != nil || value == "" {
		return ""
	}
	validated, err := endpoint.ValidateBackendEndpoint(value)
	if err != nil {
		log.Logger.Errorw("ignoring invalid legacy endpoint from metadata", "key", key, "error", err)
		return ""
	}
	return validated.String()
}
