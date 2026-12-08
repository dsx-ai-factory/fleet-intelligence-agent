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
	"sort"
	"strconv"
	"strings"
	"time"

	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
)

// gpuRows maps a GPU UUID to its column values. Each data source returns one;
// mergeGPURows layers them into table rows.
type gpuRows map[string]map[string]string

// gpuSnapshot is one collection of the GPU table, served until the next one.
type gpuSnapshot struct {
	CollectedAt time.Time
	// Rows are sorted by UUID and carry every parity column, empty when unknown.
	Rows []map[string]string
	// Sources lists the sources that returned rows, in layering order.
	Sources []string
	// Errors lists per-source failures. A failed source leaves its columns empty.
	Errors []string
}

// collector reads the GPU table from up to three sources, layered in this order:
//
//  1. FI's cached DCGM inventory: the fields fleetint already collects.
//  2. NVML: every field it exposes, formatted as nvidia-smi prints it. It wins over
//     DCGM, so shared columns match nvidia-smi.
//  3. nvidia-smi -q -x: only gpu_part_number and gpu_fru_part_number, which no
//     NVML or DCGM API exposes.
//
// A later source overrides a column only with a non-empty value.
type collector struct {
	dcgmDevices func() []nvidiadcgm.DeviceInfo
	nvml        func(context.Context) (gpuRows, error)
	smi         func(context.Context) (gpuRows, error)
	now         func() time.Time
}

func (c collector) collect(ctx context.Context) gpuSnapshot {
	snap := gpuSnapshot{CollectedAt: c.now()}
	var layers []gpuRows

	if c.dcgmDevices != nil {
		if rows := dcgmRows(c.dcgmDevices()); len(rows) > 0 {
			layers = append(layers, rows)
			snap.Sources = append(snap.Sources, "dcgm")
		}
	}
	add := func(name string, source func(context.Context) (gpuRows, error)) {
		if source == nil {
			return
		}
		rows, err := source(ctx)
		if err != nil {
			snap.Errors = append(snap.Errors, name+": "+err.Error())
		}
		if len(rows) > 0 {
			layers = append(layers, rows)
			snap.Sources = append(snap.Sources, name)
		}
	}
	add("nvml", c.nvml)
	add("nvidia-smi", c.smi)

	snap.Rows = mergeGPURows(layers...)
	return snap
}

// mergeGPURows layers the sources in order and returns one row per UUID, sorted by
// UUID, with every parity column present.
func mergeGPURows(layers ...gpuRows) []map[string]string {
	merged := gpuRows{}
	for _, layer := range layers {
		for uuid, columns := range layer {
			if uuid == "" {
				continue
			}
			row, ok := merged[uuid]
			if !ok {
				row = map[string]string{}
				merged[uuid] = row
			}
			for column, value := range columns {
				if value != "" {
					row[column] = value
				}
			}
			row[colUUID] = uuid
		}
	}

	uuids := make([]string, 0, len(merged))
	for uuid := range merged {
		uuids = append(uuids, uuid)
	}
	sort.Strings(uuids)

	rows := make([]map[string]string, 0, len(uuids))
	for _, uuid := range uuids {
		row := make(map[string]string, len(gpuParityColumns))
		for _, column := range gpuParityColumns {
			row[column] = merged[uuid][column]
		}
		rows = append(rows, row)
	}
	return rows
}

// dcgmRows maps FI's cached DCGM inventory to table columns.
func dcgmRows(devices []nvidiadcgm.DeviceInfo) gpuRows {
	rows := gpuRows{}
	for _, d := range devices {
		if d.UUID == "" {
			continue
		}
		columns := map[string]string{
			colIndex:                       strconv.FormatUint(uint64(d.ID), 10),
			colBusID:                       d.BusID,
			colProductBrand:                d.Brand,
			colModel:                       d.Model,
			colSerial:                      d.Serial,
			colVBIOSVersion:                d.VBIOSVersion,
			colDriverVersion:               d.DriverVersion,
			colCUDAVersion:                 formatCUDAVersion(d.CUDADriverVersion),
			colFabricClusterUUID:           d.FabricClusterUUID,
			colFabricGUID:                  d.FabricGUID,
			colPlatformChassisSerialNumber: d.ChassisSerial,
			colMemoryTotalMiB:              formatMiB(d.FramebufferMemoryBytes),
		}
		if d.ComputeCapability > 0 {
			// DCGM packs the compute capability as major<<16 | minor.
			columns[colComputeCapability] = fmt.Sprintf("%d.%d", (d.ComputeCapability>>16)&0xffff, d.ComputeCapability&0xffff)
		}
		setUint := func(column string, value uint32, valid bool) {
			if valid {
				columns[column] = strconv.FormatUint(uint64(value), 10)
			}
		}
		setUint(colFabricCliqueID, d.FabricCliqueID, d.FabricCliqueIDValid)
		setUint(colPlatformSlotNumber, d.SlotNumber, d.SlotNumberValid)
		setUint(colPlatformTrayIndex, d.TrayIndex, d.TrayIndexValid)
		setUint(colPlatformHostID, d.HostID, d.HostIDValid)
		setUint(colPlatformModuleID, d.ModuleID, d.ModuleIDValid)
		if d.PeerTypeValid {
			columns[colPlatformPeerType] = peerTypeName(d.PeerType)
		}
		rows[d.UUID] = columns
	}
	return rows
}

// peerTypeName prints NVML's platform peer type as nvidia-smi does.
func peerTypeName(peerType uint32) string {
	switch peerType {
	case 0:
		return "Direct Connected"
	case 1:
		return "Switch Connected"
	default:
		return strconv.FormatUint(uint64(peerType), 10)
	}
}

// formatCUDAVersion prints a CUDA driver version such as 12080 as 12.8.
func formatCUDAVersion(version int64) string {
	if version <= 0 {
		return ""
	}
	return fmt.Sprintf("%d.%d", version/1000, (version%1000)/10)
}

// formatMiB prints a byte count in whole MiB, as nvidia-smi's memory.total does.
func formatMiB(bytes uint64) string {
	if bytes == 0 {
		return ""
	}
	return strconv.FormatUint(bytes/(1024*1024), 10)
}

// formatPCIID prints a combined PCI ID as nvidia-smi's pci.device_id does, e.g. 0x233010DE.
func formatPCIID(id uint32) string {
	return fmt.Sprintf("0x%08X", id)
}

// cleanValue trims a raw value and maps nvidia-smi's "not available" markers to empty.
func cleanValue(value string) string {
	value = strings.TrimSpace(value)
	switch strings.ToUpper(value) {
	case "N/A", "[N/A]", "NOT AVAILABLE":
		return ""
	}
	return value
}
