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

import "github.com/osquery/osquery-go/plugin/table"

// Table names. fleetint's tables carry their own prefix so they never collide
// with another extension's tables, such as the nvidia-smi extension's nvidia_gpus.
const (
	TableGPUs      = "fleetint_gpus"
	TableGPUHealth = "fleetint_gpu_health"
	TableInfo      = "fleetint_info"
)

// fleetint_gpus columns. The first 35 are named and ordered as the nvidia_gpus
// table of the nvidia-smi extension (v0.3.1), so a query can move from one
// table to the other by changing only the table name. They are all TEXT, as
// nvidia-smi prints them; a value nvidia-smi reports as N/A is empty.
const (
	colUUID                        = "uuid"
	colIndex                       = "index"
	colSerial                      = "serial"
	colModel                       = "model"
	colVBIOSVersion                = "vbios_version"
	colBusID                       = "bus_id"
	colDriverVersion               = "driver_version"
	colInforomOEMVersion           = "inforom_oem_version"
	colInforomECCVersion           = "inforom_ecc_version"
	colInforomImageVersion         = "inforom_image_version"
	colFabricState                 = "fabric_state"
	colFabricStatus                = "fabric_status"
	colFabricGUID                  = "fabric_guid"
	colArchitecture                = "architecture"
	colProductBrand                = "product_brand"
	colGPUPartNumber               = "gpu_part_number"
	colBoardPartNumber             = "board_part_number"
	colGPUFRUPartNumber            = "gpu_fru_part_number"
	colPCIDeviceID                 = "pci_device_id"
	colPCISubDeviceID              = "pci_sub_device_id"
	colMemoryTotalMiB              = "memory_total_mib"
	colComputeCapability           = "compute_capability"
	colCUDAVersion                 = "cuda_version"
	colGSPFirmwareVersion          = "gsp_firmware_version"
	colInforomPowerVersion         = "inforom_power_version"
	colFabricCliqueID              = "fabric_clique_id"
	colFabricClusterUUID           = "fabric_cluster_uuid"
	colNVLinkStatus                = "nvlink_status"
	colGPUNVLinkFirmwareVersion    = "gpu_nvlink_firmware_version"
	colPlatformChassisSerialNumber = "platform_chassis_serial_number"
	colPlatformSlotNumber          = "platform_slot_number"
	colPlatformTrayIndex           = "platform_tray_index"
	colPlatformHostID              = "platform_host_id"
	colPlatformModuleID            = "platform_module_id"
	colPlatformPeerType            = "platform_peer_type"

	// colCollectedAt is fleetint's own: when the row's data was read, in Unix seconds.
	colCollectedAt = "collected_at"
)

// gpuParityColumns lists the nvidia_gpus columns in nvidia_gpus order.
var gpuParityColumns = []string{
	colUUID, colIndex, colSerial, colModel, colVBIOSVersion, colBusID, colDriverVersion,
	colInforomOEMVersion, colInforomECCVersion, colInforomImageVersion,
	colFabricState, colFabricStatus, colFabricGUID, colArchitecture, colProductBrand,
	colGPUPartNumber, colBoardPartNumber, colGPUFRUPartNumber,
	colPCIDeviceID, colPCISubDeviceID, colMemoryTotalMiB, colComputeCapability, colCUDAVersion,
	colGSPFirmwareVersion, colInforomPowerVersion, colFabricCliqueID, colFabricClusterUUID,
	colNVLinkStatus, colGPUNVLinkFirmwareVersion,
	colPlatformChassisSerialNumber, colPlatformSlotNumber, colPlatformTrayIndex,
	colPlatformHostID, colPlatformModuleID, colPlatformPeerType,
}

func gpuColumns() []table.ColumnDefinition {
	columns := make([]table.ColumnDefinition, 0, len(gpuParityColumns)+1)
	for _, name := range gpuParityColumns {
		columns = append(columns, table.TextColumn(name))
	}
	return append(columns, table.BigIntColumn(colCollectedAt))
}

// fleetint_gpu_health columns: one row per health state of a GPU component, or one
// per incident when the state lists per-device incidents.
const (
	colHealthComponent = "component"
	colHealthState     = "state"
	colHealthHealth    = "health"
	colHealthReason    = "reason"
	colHealthError     = "error"
	colHealthEntityID  = "entity_id"
	colHealthMessage   = "message"
	colHealthTime      = "time"
)

func healthColumns() []table.ColumnDefinition {
	return []table.ColumnDefinition{
		table.TextColumn(colHealthComponent),
		table.TextColumn(colHealthState),
		table.TextColumn(colHealthHealth),
		table.TextColumn(colHealthReason),
		table.TextColumn(colHealthError),
		table.TextColumn(colHealthEntityID),
		table.TextColumn(colHealthMessage),
		table.BigIntColumn(colHealthTime),
	}
}

// fleetint_info columns: one row about the agent and the GPU data it serves.
const (
	colInfoVersion         = "version"
	colInfoRevision        = "revision"
	colInfoBuildTimestamp  = "build_timestamp"
	colInfoAgentID         = "agent_id"
	colInfoExtension       = "extension"
	colInfoSocketPath      = "socket_path"
	colInfoRefreshInterval = "refresh_interval_seconds"
	colInfoGPUsCollectedAt = "gpus_collected_at"
	colInfoGPUCount        = "gpu_count"
	colInfoGPUSources      = "gpu_sources"
	colInfoGPUErrors       = "gpu_errors"
)

func infoColumns() []table.ColumnDefinition {
	return []table.ColumnDefinition{
		table.TextColumn(colInfoVersion),
		table.TextColumn(colInfoRevision),
		table.TextColumn(colInfoBuildTimestamp),
		table.TextColumn(colInfoAgentID),
		table.TextColumn(colInfoExtension),
		table.TextColumn(colInfoSocketPath),
		table.BigIntColumn(colInfoRefreshInterval),
		table.BigIntColumn(colInfoGPUsCollectedAt),
		table.IntegerColumn(colInfoGPUCount),
		table.TextColumn(colInfoGPUSources),
		table.TextColumn(colInfoGPUErrors),
	}
}
