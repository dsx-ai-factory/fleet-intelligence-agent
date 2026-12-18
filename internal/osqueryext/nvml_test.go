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
	"testing"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"github.com/stretchr/testify/assert"
)

func TestNVMLEnumNames(t *testing.T) {
	assert.Equal(t, "Hopper", architectureName(nvml.DEVICE_ARCH_HOPPER))
	assert.Equal(t, "Blackwell", architectureName(nvml.DEVICE_ARCH_BLACKWELL))
	assert.Equal(t, "Ada Lovelace", architectureName(nvml.DEVICE_ARCH_ADA))
	assert.Equal(t, "Unknown", architectureName(nvml.DEVICE_ARCH_UNKNOWN))

	assert.Equal(t, "NVIDIA", brandName(nvml.BRAND_NVIDIA))
	assert.Equal(t, "Tesla", brandName(nvml.BRAND_TESLA))
	assert.Equal(t, "Unknown", brandName(nvml.BRAND_UNKNOWN))

	assert.Equal(t, "Not Supported", fabricStateName(nvml.GPU_FABRIC_STATE_NOT_SUPPORTED))
	assert.Equal(t, "Completed", fabricStateName(nvml.GPU_FABRIC_STATE_COMPLETED))
	assert.Equal(t, "Unknown", fabricStateName(42))
}

func TestApplyFabricInfo(t *testing.T) {
	cluster := [16]uint8{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}

	completed := map[string]string{}
	applyFabricInfo(completed, nvml.GPU_FABRIC_STATE_COMPLETED, nvml.SUCCESS, 32766, cluster)
	assert.Equal(t, "Completed", completed[colFabricState])
	assert.Equal(t, nvml.SUCCESS.Error(), completed[colFabricStatus])
	assert.Equal(t, "32766", completed[colFabricCliqueID])
	assert.Equal(t, "00112233-4455-6677-8899-aabbccddeeff", completed[colFabricClusterUUID])

	notStarted := map[string]string{}
	applyFabricInfo(notStarted, nvml.GPU_FABRIC_STATE_NOT_STARTED, nvml.SUCCESS, 1, cluster)
	assert.Equal(t, map[string]string{colFabricState: "Not Started"}, notStarted,
		"status, clique and cluster are set only once registration completed")
}

func TestFormatUUID(t *testing.T) {
	assert.Equal(t, "", formatUUID([16]uint8{}))
}

func TestInt8String(t *testing.T) {
	chars := []int8{'0', '0', ':', '1', '8', 0, 'x'}
	assert.Equal(t, "00:18", int8String(chars))
	assert.Equal(t, "", int8String(nil))
}

func TestFormatNVLinkStatus(t *testing.T) {
	assert.Equal(t, "", formatNVLinkStatus(nil))
	got := formatNVLinkStatus([]nvlinkLink{{Link: 2, State: "inactive"}, {Link: 0, State: "active"}})
	assert.Equal(t, `[{"link":0,"state":"active"},{"link":2,"state":"inactive"}]`, got)
}

func TestNVLinkFirmwareVersions(t *testing.T) {
	info := &nvml.NvlinkFirmwareInfo{}
	assert.Equal(t, "", nvlinkFirmwareVersions(info))

	info.FirmwareVersion[0] = nvml.NvlinkFirmwareVersion{Major: 2, Minor: 1, SubMinor: 3}
	info.FirmwareVersion[1] = nvml.NvlinkFirmwareVersion{Major: 1, Minor: 9, SubMinor: 0}
	info.FirmwareVersion[2] = nvml.NvlinkFirmwareVersion{Major: 2, Minor: 1, SubMinor: 3}
	info.FirmwareVersion[3] = nvml.NvlinkFirmwareVersion{Major: 7, Minor: 7, SubMinor: 7} // beyond NumValidEntries
	info.NumValidEntries = 3
	assert.Equal(t, "1.9.0,2.1.3", nvlinkFirmwareVersions(info))

	info.NumValidEntries = 1000 // larger than the array: clamped
	assert.Equal(t, "0.0.0,1.9.0,2.1.3,7.7.7", nvlinkFirmwareVersions(info))
}
