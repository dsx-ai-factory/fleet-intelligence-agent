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
	"testing"
	"time"

	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGPUParityColumnsMatchNvidiaGPUs(t *testing.T) {
	// The nvidia_gpus columns of the nvidia-smi extension v0.3.1, in order.
	want := []string{
		"uuid", "index", "serial", "model", "vbios_version", "bus_id", "driver_version",
		"inforom_oem_version", "inforom_ecc_version", "inforom_image_version",
		"fabric_state", "fabric_status", "fabric_guid", "architecture", "product_brand",
		"gpu_part_number", "board_part_number", "gpu_fru_part_number",
		"pci_device_id", "pci_sub_device_id", "memory_total_mib", "compute_capability", "cuda_version",
		"gsp_firmware_version", "inforom_power_version", "fabric_clique_id", "fabric_cluster_uuid",
		"nvlink_status", "gpu_nvlink_firmware_version",
		"platform_chassis_serial_number", "platform_slot_number", "platform_tray_index",
		"platform_host_id", "platform_module_id", "platform_peer_type",
	}
	assert.Equal(t, want, gpuParityColumns)

	columns := gpuColumns()
	require.Len(t, columns, len(want)+1)
	assert.Equal(t, colCollectedAt, columns[len(columns)-1].Name)
}

func TestDCGMRowsFormatsLikeNvidiaSMI(t *testing.T) {
	rows := dcgmRows([]nvidiadcgm.DeviceInfo{
		{
			ID:                     3,
			UUID:                   "GPU-b",
			BusID:                  "00000000:18:00.0",
			Brand:                  "NVIDIA",
			Model:                  "NVIDIA H100 80GB HBM3",
			Serial:                 "1650123456789",
			VBIOSVersion:           "96.00.74.00.0D",
			DriverVersion:          "570.86.15",
			CUDADriverVersion:      12080,
			ComputeCapability:      9 << 16,
			FabricCliqueID:         7,
			FabricCliqueIDValid:    true,
			SlotNumber:             2,
			SlotNumberValid:        true,
			PeerType:               1,
			PeerTypeValid:          true,
			FabricGUID:             "0x0000000000000000",
			FramebufferMemoryBytes: 81559 * 1024 * 1024,
		},
		{UUID: ""}, // skipped
	})
	require.Len(t, rows, 1)
	row := rows["GPU-b"]
	assert.Equal(t, "3", row[colIndex])
	assert.Equal(t, "12.8", row[colCUDAVersion])
	assert.Equal(t, "9.0", row[colComputeCapability])
	assert.Equal(t, "81559", row[colMemoryTotalMiB])
	assert.Equal(t, "7", row[colFabricCliqueID])
	assert.Equal(t, "2", row[colPlatformSlotNumber])
	assert.Equal(t, "Switch Connected", row[colPlatformPeerType])
	assert.NotContains(t, row, colPlatformTrayIndex, "an invalid platform value stays unset")
}

func TestMergeGPURowsLayersSources(t *testing.T) {
	dcgm := gpuRows{
		"GPU-a": {colModel: "from dcgm", colSerial: "serial-a", colFabricGUID: "0x1"},
	}
	nvml := gpuRows{
		"GPU-a": {colModel: "from nvml", colSerial: "", colBoardPartNumber: "699-2G520-0200-000"},
		"GPU-c": {colModel: "only nvml"},
	}
	smi := gpuRows{
		"GPU-a": {colGPUPartNumber: "2330-885-A1"},
	}

	rows := mergeGPURows(dcgm, nvml, smi)
	require.Len(t, rows, 2)
	assert.Equal(t, "GPU-a", rows[0][colUUID])
	assert.Equal(t, "GPU-c", rows[1][colUUID])

	a := rows[0]
	assert.Equal(t, "from nvml", a[colModel], "a later source wins")
	assert.Equal(t, "serial-a", a[colSerial], "an empty value never overrides")
	assert.Equal(t, "0x1", a[colFabricGUID])
	assert.Equal(t, "699-2G520-0200-000", a[colBoardPartNumber])
	assert.Equal(t, "2330-885-A1", a[colGPUPartNumber])

	for _, row := range rows {
		assert.Len(t, row, len(gpuParityColumns), "every parity column is present")
	}
}

func TestMergeGPURowsIsStableAcrossRepeatedMerges(t *testing.T) {
	layer := gpuRows{}
	for _, uuid := range []string{"GPU-d", "GPU-a", "GPU-c", "GPU-b", "GPU-e"} {
		layer[uuid] = map[string]string{colModel: "m-" + uuid, colSerial: "s-" + uuid}
	}
	first := mergeGPURows(layer)
	for i := 0; i < 50; i++ {
		require.Equal(t, first, mergeGPURows(layer))
	}
}

func TestCollectorRecordsSourcesAndErrors(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	c := collector{
		dcgmDevices: func() []nvidiadcgm.DeviceInfo { return []nvidiadcgm.DeviceInfo{{UUID: "GPU-a", Model: "m"}} },
		nvml: func(context.Context) (gpuRows, error) {
			return nil, errors.New("init: Driver Not Loaded")
		},
		smi: func(context.Context) (gpuRows, error) {
			return gpuRows{"GPU-a": {colGPUPartNumber: "p"}}, nil
		},
		now: func() time.Time { return now },
	}
	snap := c.collect(context.Background())
	assert.Equal(t, now, snap.CollectedAt)
	assert.Equal(t, []string{"dcgm", "nvidia-smi"}, snap.Sources)
	assert.Equal(t, []string{"nvml: init: Driver Not Loaded"}, snap.Errors)
	require.Len(t, snap.Rows, 1)
	assert.Equal(t, "m", snap.Rows[0][colModel])
	assert.Equal(t, "p", snap.Rows[0][colGPUPartNumber])
}

func TestFormatters(t *testing.T) {
	assert.Equal(t, "", formatCUDAVersion(0))
	assert.Equal(t, "13.0", formatCUDAVersion(13000))
	assert.Equal(t, "", formatMiB(0))
	assert.Equal(t, "0x233010DE", formatPCIID(0x233010de))
	assert.Equal(t, "", cleanValue(" N/A "))
	assert.Equal(t, "", cleanValue("[N/A]"))
	assert.Equal(t, "2.1", cleanValue(" 2.1\n"))
	assert.Equal(t, "Direct Connected", peerTypeName(0))
	assert.Equal(t, "9", peerTypeName(9))
}
