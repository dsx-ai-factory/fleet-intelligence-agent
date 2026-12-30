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

package server

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/config"
)

type serverShutdownDCGM struct {
	nvidiadcgm.Instance
	shutdownCalls int
	shutdown      func() error
}

func (i *serverShutdownDCGM) Shutdown() error {
	i.shutdownCalls++
	return i.shutdown()
}

func TestServerStopWaitsForDCGMShutdownBeforeClosingDatabases(t *testing.T) {
	dbRW, dbRO, err := initializeDatabases(context.Background(), &config.Config{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = dbRW.Close(); _ = dbRO.Close() })
	started, complete := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(complete) })
	defer release()
	inst := &serverShutdownDCGM{Instance: nvidiadcgm.NewNoOp()}
	inst.shutdown = func() error {
		close(started)
		<-complete
		return nil
	}
	s := &Server{
		gpudInstance: &components.GPUdInstance{DCGMInstance: inst},
		dbRW:         dbRW,
		dbRO:         dbRO,
	}
	stopped := make(chan struct{})
	go func() { s.Stop(); close(stopped) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("server did not call DCGM shutdown")
	}
	require.Equal(t, 1, inst.shutdownCalls)
	require.NoError(t, dbRW.Ping())
	require.NoError(t, dbRO.Ping())
	select {
	case <-stopped:
		t.Fatal("server stopped before DCGM shutdown completed")
	default:
	}
	release()
	<-stopped
	require.Error(t, dbRW.Ping())
	require.Error(t, dbRO.Ping())
	s.Stop()
	require.Equal(t, 1, inst.shutdownCalls, "repeated Stop must not repeat shutdown")
}

func TestServerStopClosesDatabasesAfterDCGMShutdownTimeout(t *testing.T) {
	dbRW, dbRO, err := initializeDatabases(context.Background(), &config.Config{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = dbRW.Close(); _ = dbRO.Close() })
	inst := &serverShutdownDCGM{
		Instance: nvidiadcgm.NewNoOp(),
		shutdown: func() error { return context.DeadlineExceeded },
	}
	s := &Server{
		gpudInstance: &components.GPUdInstance{DCGMInstance: inst},
		dbRW:         dbRW,
		dbRO:         dbRO,
	}
	s.Stop()
	require.Equal(t, 1, inst.shutdownCalls)
	require.Error(t, dbRW.Ping(), "shutdown must continue after the cleanup deadline")
	require.Error(t, dbRO.Ping())
}
