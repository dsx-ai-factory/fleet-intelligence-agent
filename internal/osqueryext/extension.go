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

// Package osqueryext serves fleetint's GPU data to a local osqueryd as extension
// tables: fleetint_gpus, fleetint_gpu_health and fleetint_info.
//
// fleetint connects to osqueryd's extension socket as a client, registers the
// tables under the extension name "fleetint", and registers again whenever
// osqueryd restarts. No extra process runs, and nothing has to be listed in
// osqueryd's extensions.load. GPU data is collected on a timer and served from
// memory, so a query never calls DCGM, NVML or nvidia-smi.
package osqueryext

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	"github.com/osquery/osquery-go"
	"github.com/osquery/osquery-go/plugin/table"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/version"
)

const (
	// ExtensionName is the name fleetint registers with osqueryd. osquery
	// extension names can't contain hyphens.
	ExtensionName = "fleetint"

	// DefaultSocketPath is osqueryd's extension socket under orbit on bare metal.
	DefaultSocketPath = "/opt/orbit/orbit-osquery.em"

	// DefaultRefreshInterval is how often the GPU table is collected again. GPU
	// inventory rarely changes, so 30 minutes keeps it current.
	DefaultRefreshInterval = 30 * time.Minute

	// MaxSocketPathLength is osquery-go's limit; osqueryd appends ".<uuid>".
	MaxSocketPathLength = osquery.MaxSocketPathCharacters

	defaultSocketPoll     = time.Second
	defaultMinRetry       = time.Second
	defaultMaxRetry       = 15 * time.Second
	defaultConnectTimeout = 5 * time.Second
	defaultPingInterval   = 5 * time.Second
	shutdownWait          = 5 * time.Second
)

// Options configures the extension.
type Options struct {
	// SocketPath is osqueryd's extension socket.
	SocketPath string
	// RefreshInterval is how often the GPU table is collected.
	RefreshInterval time.Duration
	// NvidiaSMIPath is the nvidia-smi binary used for the two part-number columns.
	// Empty skips nvidia-smi.
	NvidiaSMIPath string
	// AgentID is fleetint's agent UUID, reported in fleetint_info.
	AgentID string
	// DCGMDevices returns FI's cached DCGM inventory. Nil skips it.
	DCGMDevices func() []nvidiadcgm.DeviceInfo
	// Health returns the components' latest health states. Nil serves an empty
	// fleetint_gpu_health table.
	Health func() []ComponentHealth
}

// Extension serves fleetint's tables to osqueryd.
type Extension struct {
	opts    Options
	collect func(context.Context) gpuSnapshot

	// socketPoll is how often a missing socket is checked; minRetry and maxRetry
	// bound the backoff after a failed or ended session.
	socketPoll   time.Duration
	minRetry     time.Duration
	maxRetry     time.Duration
	pingInterval time.Duration

	mu   sync.RWMutex
	snap gpuSnapshot
}

// New returns an extension for the given options.
func New(opts Options) *Extension {
	if opts.SocketPath == "" {
		opts.SocketPath = DefaultSocketPath
	}
	if opts.RefreshInterval <= 0 {
		opts.RefreshInterval = DefaultRefreshInterval
	}
	c := collector{
		dcgmDevices: opts.DCGMDevices,
		nvml:        collectNVML,
		now:         time.Now,
	}
	if opts.NvidiaSMIPath != "" {
		path := opts.NvidiaSMIPath
		c.smi = func(ctx context.Context) (gpuRows, error) { return collectNvidiaSMI(ctx, path) }
	}
	return &Extension{
		opts:         opts,
		collect:      c.collect,
		socketPoll:   defaultSocketPoll,
		minRetry:     defaultMinRetry,
		maxRetry:     defaultMaxRetry,
		pingInterval: defaultPingInterval,
	}
}

// Run serves the tables to osqueryd until ctx ends, waiting for the socket and
// reconnecting whenever osqueryd goes away. The GPU table is collected in the
// background, at once and then every RefreshInterval, so registration never
// waits for a collection. Run returns once the collection goroutine has stopped.
func (e *Extension) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		e.refreshLoop(ctx)
	}()
	err := e.serve(ctx)
	wg.Wait()
	return err
}

func (e *Extension) refreshLoop(ctx context.Context) {
	e.refresh(ctx)
	ticker := time.NewTicker(e.opts.RefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.refresh(ctx)
		}
	}
}

func (e *Extension) refresh(ctx context.Context) {
	snap := e.collect(ctx)
	e.mu.Lock()
	e.snap = snap
	e.mu.Unlock()
	if len(snap.Errors) > 0 {
		log.Logger.Warnw("osquery extension: GPU collection incomplete",
			"gpus", len(snap.Rows), "sources", snap.Sources, "errors", snap.Errors)
		return
	}
	log.Logger.Debugw("osquery extension: GPU collection done", "gpus", len(snap.Rows), "sources", snap.Sources)
}

func (e *Extension) snapshot() gpuSnapshot {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.snap
}

var errSocketMissing = errors.New("osqueryd extension socket not found")

func (e *Extension) serve(ctx context.Context) error {
	waiting := false
	failures := 0
	for {
		registered, err := e.serveOnce(ctx)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if registered {
			failures = 0
		}

		delay := e.socketPoll
		if errors.Is(err, errSocketMissing) {
			if !waiting {
				log.Logger.Infow("osquery extension: waiting for osqueryd's extension socket", "socket", e.opts.SocketPath)
				waiting = true
			}
		} else {
			waiting = false
			delay = e.retryDelay(failures)
			failures++
			log.Logger.Warnw("osquery extension: not connected to osqueryd, retrying",
				"socket", e.opts.SocketPath, "error", err, "retry_in", delay)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

// retryDelay doubles from minRetry up to maxRetry with consecutive failures.
func (e *Extension) retryDelay(failures int) time.Duration {
	delay := e.minRetry
	for i := 0; i < failures && delay < e.maxRetry; i++ {
		delay *= 2
	}
	if delay > e.maxRetry {
		delay = e.maxRetry
	}
	return delay
}

// serveOnce registers with osqueryd and serves until osqueryd goes away or ctx
// ends. registered reports whether osqueryd accepted the registration, which
// resets serve's backoff. It is true once a ping succeeds, and also when
// osquery-go's Start returns nil, which it does only after registering and then
// serving until stopped. A session that osqueryd ends before the first ping (a
// restart, or its watchdog replacing a worker) therefore still counts.
//
// It runs osquery-go's Start and its own ping loop instead of Run: Run's
// unbuffered result channel leaks a goroutine each time osqueryd goes away.
func (e *Extension) serveOnce(ctx context.Context) (registered bool, err error) {
	if _, statErr := os.Stat(e.opts.SocketPath); statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return false, errSocketMissing
		}
		return false, fmt.Errorf("socket: %w", statErr)
	}

	// The ping loop has its own connection rather than sharing the server's
	// through WithClient. The server then closes its own client on Shutdown,
	// which makes a Start that runs after Shutdown refuse to register. With a
	// shared client, that Start would register and serve on unstopped.
	client, err := osquery.NewClient(e.opts.SocketPath, defaultConnectTimeout)
	if err != nil {
		return false, fmt.Errorf("connect: %w", err)
	}
	defer client.Close()

	server, err := osquery.NewExtensionManagerServer(ExtensionName, e.opts.SocketPath,
		osquery.ExtensionVersion(version.Version),
		osquery.ServerTimeout(defaultConnectTimeout),
	)
	if err != nil {
		return false, fmt.Errorf("extension server: %w", err)
	}
	server.RegisterPlugin(e.Plugins()...)

	started := make(chan error, 1)
	go func() { started <- server.Start() }()
	// Deregistering fails whenever osqueryd is already gone, so its error is
	// only worth a debug line.
	shutdown := func() {
		if shutdownErr := server.Shutdown(context.Background()); shutdownErr != nil {
			log.Logger.Debugw("osquery extension: shutting down the extension server", "error", shutdownErr)
		}
	}
	// stop reports whether Start returned nil, that is, whether it had registered.
	stop := func() (served bool) {
		shutdown()
		select {
		case startErr := <-started:
			if startErr != nil {
				log.Logger.Debugw("osquery extension: extension server stopped", "error", startErr)
			}
			return startErr == nil
		case <-time.After(shutdownWait):
			log.Logger.Warnw("osquery extension: extension server still running after shutdown", "waited", shutdownWait)
			return false
		}
	}

	ticker := time.NewTicker(e.pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			stop()
			return registered, ctx.Err()

		case startErr := <-started:
			shutdown()
			if startErr == nil {
				return true, errors.New("osqueryd ended the extension session")
			}
			return registered, startErr

		case <-ticker.C:
			status, pingErr := client.PingContext(ctx)
			if pingErr == nil && status != nil && status.Code != 0 {
				pingErr = fmt.Errorf("status %d: %s", status.Code, status.Message)
			}
			if pingErr != nil {
				if stop() {
					registered = true
				}
				return registered, fmt.Errorf("ping: %w", pingErr)
			}
			if !registered {
				registered = true
				log.Logger.Infow("osquery extension: serving tables",
					"socket", e.opts.SocketPath, "tables", []string{TableGPUs, TableGPUHealth, TableInfo})
			}
		}
	}
}

// Plugins returns the extension's table plugins.
func (e *Extension) Plugins() []osquery.OsqueryPlugin {
	return []osquery.OsqueryPlugin{
		table.NewPlugin(TableGPUs, gpuColumns(), e.generateGPUs,
			table.WithDescription("GPUs as fleetint reads them, with the columns of the nvidia-smi extension's nvidia_gpus table.")),
		table.NewPlugin(TableGPUHealth, healthColumns(), e.generateHealth,
			table.WithDescription("Latest health states of fleetint's GPU components.")),
		table.NewPlugin(TableInfo, infoColumns(), e.generateInfo,
			table.WithDescription("The fleetint agent and the GPU data it serves.")),
	}
}

func (e *Extension) generateGPUs(context.Context, table.QueryContext) ([]map[string]string, error) {
	snap := e.snapshot()
	collectedAt := unixString(snap.CollectedAt)
	rows := make([]map[string]string, 0, len(snap.Rows))
	for _, row := range snap.Rows {
		out := make(map[string]string, len(row)+1)
		for k, v := range row {
			out[k] = v
		}
		out[colCollectedAt] = collectedAt
		rows = append(rows, out)
	}
	return rows, nil
}

func (e *Extension) generateHealth(context.Context, table.QueryContext) ([]map[string]string, error) {
	if e.opts.Health == nil {
		return []map[string]string{}, nil
	}
	rows := healthRows(e.opts.Health())
	if rows == nil {
		rows = []map[string]string{}
	}
	return rows, nil
}

func (e *Extension) generateInfo(context.Context, table.QueryContext) ([]map[string]string, error) {
	snap := e.snapshot()
	return []map[string]string{{
		colInfoVersion:         version.Version,
		colInfoRevision:        version.Revision,
		colInfoBuildTimestamp:  version.BuildTimestamp,
		colInfoAgentID:         e.opts.AgentID,
		colInfoExtension:       ExtensionName,
		colInfoSocketPath:      e.opts.SocketPath,
		colInfoRefreshInterval: strconv.FormatInt(int64(e.opts.RefreshInterval/time.Second), 10),
		colInfoGPUsCollectedAt: unixString(snap.CollectedAt),
		colInfoGPUCount:        strconv.Itoa(len(snap.Rows)),
		colInfoGPUSources:      strings.Join(snap.Sources, ","),
		colInfoGPUErrors:       strings.Join(snap.Errors, "; "),
	}}, nil
}

// unixString prints t in Unix seconds, or empty for the zero time.
func unixString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return strconv.FormatInt(t.Unix(), 10)
}
