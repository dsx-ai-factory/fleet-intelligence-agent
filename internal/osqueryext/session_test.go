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
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/apache/thrift/lib/go/thrift"
	osquerygen "github.com/osquery/osquery-go/gen/osquery"
	"github.com/osquery/osquery-go/transport"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeOsqueryd is osqueryd's extension manager: it takes registrations on its
// socket and reads a registered extension's tables over the extension's own
// socket. stop is osqueryd going away: the socket disappears and every
// connection drops.
type fakeOsqueryd struct {
	sock string
	ln   net.Listener
	wg   sync.WaitGroup

	mu         sync.Mutex
	stopped    bool
	conns      []net.Conn
	nextUUID   osquerygen.ExtensionRouteUUID
	registered map[osquerygen.ExtensionRouteUUID]string
}

var _ osquerygen.ExtensionManager = (*fakeOsqueryd)(nil)

// shortSocketPath returns a socket path in a short temporary directory:
// osquery-go refuses paths over 97 characters, and t.TempDir() can exceed that.
func shortSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "oqx")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "osquery.em")
}

// startFakeOsqueryd listens on sock and hands out extension UUIDs from firstUUID.
func startFakeOsqueryd(t *testing.T, sock string, firstUUID osquerygen.ExtensionRouteUUID) *fakeOsqueryd {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	require.NoError(t, err)
	f := &fakeOsqueryd{
		sock:       sock,
		ln:         ln,
		nextUUID:   firstUUID,
		registered: map[osquerygen.ExtensionRouteUUID]string{},
	}
	f.wg.Add(1)
	go f.acceptLoop()
	t.Cleanup(f.stop)
	return f
}

func (f *fakeOsqueryd) acceptLoop() {
	defer f.wg.Done()
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		if f.stopped {
			f.mu.Unlock()
			_ = conn.Close()
			return
		}
		f.conns = append(f.conns, conn)
		f.wg.Add(1)
		f.mu.Unlock()
		go f.handle(conn)
	}
}

func (f *fakeOsqueryd) handle(conn net.Conn) {
	defer f.wg.Done()
	defer func() { _ = conn.Close() }()
	protocol := thrift.NewTBinaryProtocolConf(thrift.NewTSocketFromConnConf(conn, nil), nil)
	processor := osquerygen.NewExtensionManagerProcessor(f)
	for {
		if _, err := processor.Process(context.Background(), protocol, protocol); err != nil {
			return
		}
	}
}

func (f *fakeOsqueryd) stop() {
	f.mu.Lock()
	if f.stopped {
		f.mu.Unlock()
		return
	}
	f.stopped = true
	_ = f.ln.Close() // removes the socket file
	for _, conn := range f.conns {
		_ = conn.Close()
	}
	f.mu.Unlock()
	f.wg.Wait()
}

// extension returns the UUID the named extension is registered under.
func (f *fakeOsqueryd) extension(name string) (osquerygen.ExtensionRouteUUID, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for uuid, registered := range f.registered {
		if registered == name {
			return uuid, true
		}
	}
	return 0, false
}

func (f *fakeOsqueryd) waitForExtension(t *testing.T, name string) osquerygen.ExtensionRouteUUID {
	t.Helper()
	var uuid osquerygen.ExtensionRouteUUID
	require.Eventually(t, func() bool {
		var ok bool
		uuid, ok = f.extension(name)
		return ok
	}, 10*time.Second, 10*time.Millisecond, "%s never registered", name)
	return uuid
}

// query generates a table the way osqueryd does: over the extension's own
// socket, on a connection used for that one call.
func (f *fakeOsqueryd) query(t *testing.T, uuid osquerygen.ExtensionRouteUUID, tableName string) []map[string]string {
	t.Helper()
	trans, err := transport.Open(fmt.Sprintf("%s.%d", f.sock, uuid), time.Second)
	require.NoError(t, err)
	defer func() { _ = trans.Close() }()
	client := osquerygen.NewExtensionClientFactory(trans, thrift.NewTBinaryProtocolFactoryConf(nil))
	resp, err := client.Call(context.Background(), "table", tableName,
		osquerygen.ExtensionPluginRequest{"action": "generate", "context": "{}"})
	require.NoError(t, err)
	require.NotNil(t, resp.Status)
	require.Equal(t, int32(0), resp.Status.Code, resp.Status.Message)
	return resp.Response
}

// endSession is osqueryd ending an extension's session as it does when it shuts
// down: it calls the extension's shutdown over the extension's own socket.
func (f *fakeOsqueryd) endSession(t *testing.T, uuid osquerygen.ExtensionRouteUUID) {
	t.Helper()
	trans, err := transport.Open(fmt.Sprintf("%s.%d", f.sock, uuid), time.Second)
	require.NoError(t, err)
	defer func() { _ = trans.Close() }()
	client := osquerygen.NewExtensionClientFactory(trans, thrift.NewTBinaryProtocolFactoryConf(nil))
	require.NoError(t, client.Shutdown(context.Background()))
}

func (f *fakeOsqueryd) RegisterExtension(_ context.Context, info *osquerygen.InternalExtensionInfo, _ osquerygen.ExtensionRegistry) (*osquerygen.ExtensionStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, name := range f.registered {
		if name == info.Name {
			return &osquerygen.ExtensionStatus{Code: 1, Message: "Duplicate extension registered"}, nil
		}
	}
	uuid := f.nextUUID
	f.nextUUID++
	f.registered[uuid] = info.Name
	return &osquerygen.ExtensionStatus{Code: 0, Message: "OK", UUID: uuid}, nil
}

func (f *fakeOsqueryd) DeregisterExtension(_ context.Context, uuid osquerygen.ExtensionRouteUUID) (*osquerygen.ExtensionStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.registered[uuid]; !ok {
		return &osquerygen.ExtensionStatus{Code: 1, Message: "No extension UUID registered"}, nil
	}
	delete(f.registered, uuid)
	return &osquerygen.ExtensionStatus{Code: 0, Message: "OK"}, nil
}

func (f *fakeOsqueryd) Ping(context.Context) (*osquerygen.ExtensionStatus, error) {
	return &osquerygen.ExtensionStatus{Code: 0, Message: "OK"}, nil
}

func (f *fakeOsqueryd) Call(context.Context, string, string, osquerygen.ExtensionPluginRequest) (*osquerygen.ExtensionResponse, error) {
	return &osquerygen.ExtensionResponse{Status: &osquerygen.ExtensionStatus{Code: 1, Message: "not implemented"}}, nil
}

func (f *fakeOsqueryd) Shutdown(context.Context) error { return nil }

func (f *fakeOsqueryd) Extensions(context.Context) (osquerygen.InternalExtensionList, error) {
	return osquerygen.InternalExtensionList{}, nil
}

func (f *fakeOsqueryd) Options(context.Context) (osquerygen.InternalOptionList, error) {
	return osquerygen.InternalOptionList{}, nil
}

func (f *fakeOsqueryd) Query(context.Context, string) (*osquerygen.ExtensionResponse, error) {
	return &osquerygen.ExtensionResponse{Status: &osquerygen.ExtensionStatus{Code: 1, Message: "not implemented"}}, nil
}

func (f *fakeOsqueryd) GetQueryColumns(context.Context, string) (*osquerygen.ExtensionResponse, error) {
	return &osquerygen.ExtensionResponse{Status: &osquerygen.ExtensionStatus{Code: 1, Message: "not implemented"}}, nil
}

func sessionExtension(t *testing.T, sock string) *Extension {
	t.Helper()
	e := testExtension(t, &gpuSnapshot{CollectedAt: time.Unix(1, 0)})
	e.opts.SocketPath = sock
	e.pingInterval = 20 * time.Millisecond
	e.minRetry = 10 * time.Millisecond
	e.maxRetry = 50 * time.Millisecond
	return e
}

func TestRunRegistersAgainAfterOsquerydRestarts(t *testing.T) {
	sock := shortSocketPath(t)
	first := startFakeOsqueryd(t, sock, 1)
	e := sessionExtension(t, sock)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()

	uuid := first.waitForExtension(t, ExtensionName)
	info := first.query(t, uuid, TableInfo)
	require.Len(t, info, 1)
	assert.Equal(t, "agent-1", info[0][colInfoAgentID])

	first.stop()
	second := startFakeOsqueryd(t, sock, 101)
	uuid = second.waitForExtension(t, ExtensionName)
	info = second.query(t, uuid, TableInfo)
	require.Len(t, info, 1)
	assert.Equal(t, sock, info[0][colInfoSocketPath])

	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * shutdownWait):
		t.Fatal("Run didn't return after its context ended")
	}
	_, registered := second.extension(ExtensionName)
	assert.False(t, registered, "Run deregisters on the way out")
	leftover, err := filepath.Glob(sock + ".*")
	require.NoError(t, err)
	assert.Empty(t, leftover, "the extension's own sockets are closed")
}

// Shutdown can run before or after Start registers. Repeating gives both orders
// a chance: either way, a session that ends must leave nothing registered or
// listening, and must not wait out shutdownWait.
func TestEndedSessionLeavesNothingRegistered(t *testing.T) {
	sock := shortSocketPath(t)
	osqueryd := startFakeOsqueryd(t, sock, 1)
	e := sessionExtension(t, sock)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for i := 0; i < 5; i++ {
		start := time.Now()
		_, err := e.serveOnce(ctx)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Less(t, time.Since(start), shutdownWait, "attempt %d: the extension server didn't stop", i)

		_, registered := osqueryd.extension(ExtensionName)
		assert.False(t, registered, "attempt %d: still registered", i)
		leftover, err := filepath.Glob(sock + ".*")
		require.NoError(t, err)
		assert.Empty(t, leftover, "attempt %d: extension socket left open", i)
	}
}

type sessionResult struct {
	registered bool
	err        error
}

func startSession(e *Extension) <-chan sessionResult {
	result := make(chan sessionResult, 1)
	go func() {
		registered, err := e.serveOnce(context.Background())
		result <- sessionResult{registered, err}
	}()
	return result
}

func waitSession(t *testing.T, result <-chan sessionResult) sessionResult {
	t.Helper()
	select {
	case r := <-result:
		return r
	case <-time.After(2 * shutdownWait):
		t.Fatal("the session didn't end")
		return sessionResult{}
	}
}

// osqueryd ends its extensions' sessions when it shuts down, which can happen
// before fleetint's first ping. The session had registered, so it must reset
// serve's backoff.
func TestSessionEndedByOsquerydBeforeTheFirstPingCountsAsRegistered(t *testing.T) {
	sock := shortSocketPath(t)
	osqueryd := startFakeOsqueryd(t, sock, 1)
	e := sessionExtension(t, sock)
	e.pingInterval = time.Hour

	result := startSession(e)
	osqueryd.endSession(t, osqueryd.waitForExtension(t, ExtensionName))
	r := waitSession(t, result)
	assert.True(t, r.registered)
	assert.Error(t, r.err)
}

// When osqueryd's watchdog replaces a worker, the session goes away without a
// word and the next ping fails. If that is the first ping, the session had still
// registered, so it must reset serve's backoff.
func TestSessionLostBeforeTheFirstPingCountsAsRegistered(t *testing.T) {
	sock := shortSocketPath(t)
	osqueryd := startFakeOsqueryd(t, sock, 1)
	e := sessionExtension(t, sock)
	e.pingInterval = time.Second

	result := startSession(e)
	osqueryd.waitForExtension(t, ExtensionName)
	osqueryd.stop()
	r := waitSession(t, result)
	assert.True(t, r.registered)
	assert.Error(t, r.err)
}

// A registration osqueryd refuses must not reset serve's backoff.
func TestRefusedRegistrationDoesNotCountAsRegistered(t *testing.T) {
	sock := shortSocketPath(t)
	osqueryd := startFakeOsqueryd(t, sock, 1)
	osqueryd.mu.Lock()
	osqueryd.registered[999] = ExtensionName // osqueryd refuses a second extension of that name
	osqueryd.mu.Unlock()
	e := sessionExtension(t, sock)
	e.pingInterval = time.Hour

	r := waitSession(t, startSession(e))
	assert.False(t, r.registered)
	assert.Error(t, r.err)
}
