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

package dcgmversion

import (
	"errors"
	"testing"

	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	godcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// versionReadInstance exposes availability and the session gate without native
// state, allowing the version-probe lifecycle to be tested without a GPU.
type versionReadInstance struct {
	nvidiadcgm.Instance
	available bool
	gateHeld  bool
}

func (i *versionReadInstance) DCGMExists() bool { return i.available }

func (i *versionReadInstance) ConnectionError() error {
	if !i.available {
		return nvidiadcgm.ErrDCGMUnavailable
	}
	return nil
}

func (i *versionReadInstance) AcquireSession() func() {
	i.gateHeld = true
	return func() { i.gateHeld = false }
}

func TestExtractVersion(t *testing.T) {
	t.Run("extracts version", func(t *testing.T) {
		version, err := extractVersion("arch:x86_64;version: 4.2.3;build:123")
		assert.NoError(t, err)
		assert.Equal(t, "4.2.3", version)
	})

	t.Run("returns error when missing", func(t *testing.T) {
		version, err := extractVersion("arch:x86_64;build:123")
		assert.Error(t, err)
		assert.Empty(t, version)
	})

	t.Run("returns error when empty", func(t *testing.T) {
		version, err := extractVersion("arch:x86_64;version: ;build:123")
		assert.Error(t, err)
		assert.Empty(t, version)
	})
}

// TestManagedVersionProbeUnavailable ensures an outage never opens a new native
// connection or invokes the version API through machine-info collection.
func TestManagedVersionProbeUnavailable(t *testing.T) {
	originalRead, originalRetain := getHostengineVersionInfo, retainLibraryForRead
	t.Cleanup(func() {
		getHostengineVersionInfo, retainLibraryForRead = originalRead, originalRetain
	})
	getHostengineVersionInfo = func() (godcgm.VersionInfo, error) {
		t.Fatal("unavailable DCGM must not be queried")
		return godcgm.VersionInfo{}, nil
	}
	retainLibraryForRead = func(nvidiadcgm.Instance) (func(), error) {
		t.Fatal("unavailable DCGM must not acquire a native reference")
		return nil, nil
	}

	for _, inst := range []nvidiadcgm.Instance{nil, nvidiadcgm.NewNoOp()} {
		version, err := DetectHostengineVersionWithInstance(inst)
		require.ErrorIs(t, err, nvidiadcgm.ErrDCGMUnavailable)
		assert.Empty(t, version)
	}
}

// TestManagedVersionProbeNativeLease checks that native access has a retained
// owner but holds no session gate, and that all return paths release the lease.
func TestManagedVersionProbeNativeLease(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		err  error
	}{
		{name: "success", raw: "version:4.2.3;arch:x86_64"},
		{name: "native error", err: errors.New("Host engine connection invalid/disconnected")},
		{name: "malformed version", raw: "arch:x86_64"},
	} {
		t.Run(test.name, func(t *testing.T) {
			originalRead, originalRetain := getHostengineVersionInfo, retainLibraryForRead
			t.Cleanup(func() {
				getHostengineVersionInfo, retainLibraryForRead = originalRead, originalRetain
			})
			inst := &versionReadInstance{available: true}
			retained, releases := false, 0
			retainLibraryForRead = func(got nvidiadcgm.Instance) (func(), error) {
				require.Same(t, inst, got)
				require.True(t, inst.gateHeld, "lease acquisition must pin the session owner")
				retained = true
				return func() {
					releases++
					retained = false
				}, nil
			}
			getHostengineVersionInfo = func() (godcgm.VersionInfo, error) {
				require.True(t, retained)
				require.False(t, inst.gateHeld, "a blocked RPC must not prevent invalidation")
				return godcgm.VersionInfo{RawBuildInfoString: test.raw}, test.err
			}

			version, err := DetectHostengineVersionWithInstance(inst)
			assert.Equal(t, 1, releases)
			assert.False(t, inst.gateHeld)
			if test.name == "success" {
				require.NoError(t, err)
				assert.Equal(t, "4.2.3", version)
			} else {
				require.Error(t, err)
				assert.Empty(t, version)
				if test.err != nil {
					assert.ErrorIs(t, err, test.err)
				}
			}
		})
	}
}

// TestManagedVersionProbeRejectsRetiredOwner prevents a delayed successful
// response from making a disconnected session appear current.
func TestManagedVersionProbeRejectsRetiredOwner(t *testing.T) {
	originalRead, originalRetain := getHostengineVersionInfo, retainLibraryForRead
	t.Cleanup(func() {
		getHostengineVersionInfo, retainLibraryForRead = originalRead, originalRetain
	})
	inst := &versionReadInstance{available: true}
	released := false
	retainLibraryForRead = func(nvidiadcgm.Instance) (func(), error) {
		return func() { released = true }, nil
	}
	getHostengineVersionInfo = func() (godcgm.VersionInfo, error) {
		inst.available = false
		return godcgm.VersionInfo{RawBuildInfoString: "version:4.2.3"}, nil
	}

	version, err := DetectHostengineVersionWithInstance(inst)
	require.ErrorIs(t, err, nvidiadcgm.ErrDCGMUnavailable)
	assert.Empty(t, version)
	assert.True(t, released)
}

// TestManagedVersionProbeRetainFailure releases the short owner gate and avoids
// native access when retirement wins the race with read-reference acquisition.
func TestManagedVersionProbeRetainFailure(t *testing.T) {
	originalRead, originalRetain := getHostengineVersionInfo, retainLibraryForRead
	t.Cleanup(func() {
		getHostengineVersionInfo, retainLibraryForRead = originalRead, originalRetain
	})
	inst := &versionReadInstance{available: true}
	retainLibraryForRead = func(nvidiadcgm.Instance) (func(), error) {
		require.True(t, inst.gateHeld)
		return nil, nvidiadcgm.ErrDCGMUnavailable
	}
	getHostengineVersionInfo = func() (godcgm.VersionInfo, error) {
		t.Fatal("a failed lease must prevent native access")
		return godcgm.VersionInfo{}, nil
	}

	version, err := DetectHostengineVersionWithInstance(inst)
	require.ErrorIs(t, err, nvidiadcgm.ErrDCGMUnavailable)
	assert.Empty(t, version)
	assert.False(t, inst.gateHeld)
}
