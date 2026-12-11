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

package osqueryext

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	osquerygen "github.com/osquery/osquery-go/gen/osquery"
	"github.com/osquery/osquery-go/plugin/table"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testExtension(t *testing.T, snap *gpuSnapshot) *Extension {
	t.Helper()
	e := New(Options{
		SocketPath:      filepath.Join(t.TempDir(), "missing.em"),
		RefreshInterval: time.Hour,
		AgentID:         "agent-1",
		Health:          healthFixture,
	})
	e.collect = func(context.Context) gpuSnapshot { return *snap }
	e.socketPoll = 5 * time.Millisecond
	return e
}

func generate(t *testing.T, e *Extension, name string) []map[string]string {
	t.Helper()
	for _, plugin := range e.Plugins() {
		if plugin.Name() != name {
			continue
		}
		assert.Equal(t, "table", plugin.RegistryName())
		resp := plugin.Call(context.Background(), osquerygen.ExtensionPluginRequest{"action": "generate", "context": "{}"})
		require.NotNil(t, resp.Status)
		require.Equal(t, int32(0), resp.Status.Code, resp.Status.Message)
		return resp.Response
	}
	t.Fatalf("no plugin %s", name)
	return nil
}

func TestPluginsServeTheSnapshot(t *testing.T) {
	collectedAt := time.Unix(1_800_000_123, 0)
	snap := gpuSnapshot{
		CollectedAt: collectedAt,
		Rows:        mergeGPURows(gpuRows{"GPU-a": {colModel: "m"}}),
		Sources:     []string{"dcgm", "nvml"},
		Errors:      []string{"nvidia-smi: timeout"},
	}
	e := testExtension(t, &snap)
	e.refresh(context.Background())

	gpus := generate(t, e, TableGPUs)
	require.Len(t, gpus, 1)
	assert.Equal(t, "GPU-a", gpus[0][colUUID])
	assert.Equal(t, "m", gpus[0][colModel])
	assert.Equal(t, "1800000123", gpus[0][colCollectedAt])
	assert.Len(t, gpus[0], len(gpuColumns()))
	_, shared := e.snapshot().Rows[0][colCollectedAt]
	assert.False(t, shared, "serving a query doesn't change the snapshot")

	health := generate(t, e, TableGPUHealth)
	assert.Len(t, health, 3)

	info := generate(t, e, TableInfo)
	require.Len(t, info, 1)
	assert.Equal(t, ExtensionName, info[0][colInfoExtension])
	assert.Equal(t, "agent-1", info[0][colInfoAgentID])
	assert.Equal(t, "3600", info[0][colInfoRefreshInterval])
	assert.Equal(t, "1", info[0][colInfoGPUCount])
	assert.Equal(t, "dcgm,nvml", info[0][colInfoGPUSources])
	assert.Equal(t, "nvidia-smi: timeout", info[0][colInfoGPUErrors])
	assert.Equal(t, "1800000123", info[0][colInfoGPUsCollectedAt])
	assert.Len(t, info[0], len(infoColumns()))
}

func TestPluginsBeforeTheFirstCollection(t *testing.T) {
	e := New(Options{})
	assert.Equal(t, DefaultSocketPath, e.opts.SocketPath)
	assert.Equal(t, DefaultRefreshInterval, e.opts.RefreshInterval)
	assert.Empty(t, generate(t, e, TableGPUs))
	assert.Empty(t, generate(t, e, TableGPUHealth), "no health source serves an empty table")
	assert.Equal(t, "", generate(t, e, TableInfo)[0][colInfoGPUsCollectedAt])
}

func TestPluginColumnsAreUnique(t *testing.T) {
	for name, columns := range map[string][]table.ColumnDefinition{
		TableGPUs:      gpuColumns(),
		TableGPUHealth: healthColumns(),
		TableInfo:      infoColumns(),
	} {
		seen := map[string]bool{}
		for _, c := range columns {
			assert.False(t, seen[c.Name], "%s: duplicate column %s", name, c.Name)
			seen[c.Name] = true
		}
	}
}

func TestRunWaitsForTheSocketUntilCanceled(t *testing.T) {
	e := testExtension(t, &gpuSnapshot{CollectedAt: time.Unix(1, 0)})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := e.Run(ctx)
	assert.True(t, errors.Is(err, context.DeadlineExceeded), "got %v", err)
	assert.Equal(t, time.Unix(1, 0), e.snapshot().CollectedAt, "Run collects in the background and waits for it")
}

func TestServeOnceReportsAMissingSocket(t *testing.T) {
	e := testExtension(t, &gpuSnapshot{})
	registered, err := e.serveOnce(context.Background())
	assert.False(t, registered)
	assert.ErrorIs(t, err, errSocketMissing)
}

func TestRetryDelayBacksOff(t *testing.T) {
	e := New(Options{})
	assert.Equal(t, time.Second, e.retryDelay(0))
	assert.Equal(t, 2*time.Second, e.retryDelay(1))
	assert.Equal(t, 8*time.Second, e.retryDelay(3))
	assert.Equal(t, 15*time.Second, e.retryDelay(4), "capped")
	assert.Equal(t, 15*time.Second, e.retryDelay(100))
}
