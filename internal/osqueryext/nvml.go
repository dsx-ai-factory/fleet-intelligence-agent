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
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
)

// NVML symbols newer than the oldest driver fleetint supports. Calling a symbol
// the loaded libnvidia-ml lacks would crash the process, so each is looked up first.
const (
	symGspFirmwareVersion = "nvmlDeviceGetGspFirmwareVersion"
	symGpuFabricInfo      = "nvmlDeviceGetGpuFabricInfo"
	symNvLinkInfo         = "nvmlDeviceGetNvLinkInfo"
	symArchitecture       = "nvmlDeviceGetArchitecture"
)

// collectNVML reads every GPU NVML enumerates. It loads NVML for the duration of
// the call only.
func collectNVML(ctx context.Context) (gpuRows, error) {
	if ret := nvml.Init(); ret != nvml.SUCCESS {
		return nil, fmt.Errorf("init: %s", ret.Error())
	}
	defer func() { _ = nvml.Shutdown() }()

	has := func(symbol string) bool { return nvml.Extensions().LookupSymbol(symbol) == nil }
	symbols := map[string]bool{
		symGspFirmwareVersion: has(symGspFirmwareVersion),
		symGpuFabricInfo:      has(symGpuFabricInfo),
		symNvLinkInfo:         has(symNvLinkInfo),
		symArchitecture:       has(symArchitecture),
	}

	driverVersion := ""
	if version, ret := nvml.SystemGetDriverVersion(); ret == nvml.SUCCESS {
		driverVersion = cleanValue(version)
	}
	cudaVersion := ""
	if version, ret := nvml.SystemGetCudaDriverVersion(); ret == nvml.SUCCESS {
		cudaVersion = formatCUDAVersion(int64(version))
	}

	count, ret := nvml.DeviceGetCount()
	if ret != nvml.SUCCESS {
		return nil, fmt.Errorf("device count: %s", ret.Error())
	}

	rows := gpuRows{}
	var errs []string
	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return rows, err
		}
		device, ret := nvml.DeviceGetHandleByIndex(i)
		if ret != nvml.SUCCESS {
			errs = append(errs, fmt.Sprintf("gpu %d: handle: %s", i, ret.Error()))
			continue
		}
		uuid, ret := device.GetUUID()
		if ret != nvml.SUCCESS {
			errs = append(errs, fmt.Sprintf("gpu %d: uuid: %s", i, ret.Error()))
			continue
		}
		if strings.TrimSpace(uuid) == "" {
			errs = append(errs, fmt.Sprintf("gpu %d: empty uuid", i))
			continue
		}
		columns := nvmlDeviceColumns(device, symbols)
		columns[colDriverVersion] = driverVersion
		columns[colCUDAVersion] = cudaVersion
		if _, ok := columns[colIndex]; !ok {
			columns[colIndex] = strconv.Itoa(i)
		}
		rows[strings.TrimSpace(uuid)] = columns
	}
	if len(errs) > 0 {
		return rows, errors.New(strings.Join(errs, "; "))
	}
	return rows, nil
}

// nvmlDeviceColumns reads one GPU. A call that fails leaves its column unset.
func nvmlDeviceColumns(device nvml.Device, symbols map[string]bool) map[string]string {
	columns := map[string]string{}
	setString := func(column string) func(string, nvml.Return) {
		return func(value string, ret nvml.Return) {
			if ret == nvml.SUCCESS {
				columns[column] = cleanValue(value)
			}
		}
	}

	if index, ret := device.GetIndex(); ret == nvml.SUCCESS {
		columns[colIndex] = strconv.Itoa(index)
	}
	setString(colModel)(device.GetName())
	setString(colSerial)(device.GetSerial())
	setString(colVBIOSVersion)(device.GetVbiosVersion())
	setString(colBoardPartNumber)(device.GetBoardPartNumber())
	setString(colInforomImageVersion)(device.GetInforomImageVersion())
	setString(colInforomOEMVersion)(device.GetInforomVersion(nvml.INFOROM_OEM))
	setString(colInforomECCVersion)(device.GetInforomVersion(nvml.INFOROM_ECC))
	setString(colInforomPowerVersion)(device.GetInforomVersion(nvml.INFOROM_POWER))
	if symbols[symGspFirmwareVersion] {
		setString(colGSPFirmwareVersion)(device.GetGspFirmwareVersion())
	}

	if pci, ret := device.GetPciInfo(); ret == nvml.SUCCESS {
		columns[colBusID] = int8String(pci.BusId[:])
		columns[colPCIDeviceID] = formatPCIID(pci.PciDeviceId)
		columns[colPCISubDeviceID] = formatPCIID(pci.PciSubSystemId)
	}
	if memory, ret := device.GetMemoryInfo(); ret == nvml.SUCCESS {
		columns[colMemoryTotalMiB] = formatMiB(memory.Total)
	}
	if major, minor, ret := device.GetCudaComputeCapability(); ret == nvml.SUCCESS {
		columns[colComputeCapability] = fmt.Sprintf("%d.%d", major, minor)
	}
	if brand, ret := device.GetBrand(); ret == nvml.SUCCESS {
		columns[colProductBrand] = brandName(brand)
	}
	if symbols[symArchitecture] {
		if arch, ret := device.GetArchitecture(); ret == nvml.SUCCESS {
			columns[colArchitecture] = architectureName(arch)
		}
	}
	if symbols[symGpuFabricInfo] {
		if info, ret := device.GetGpuFabricInfo(); ret == nvml.SUCCESS {
			applyFabricInfo(columns, info.State, nvml.Return(info.Status), info.CliqueId, info.ClusterUuid)
		}
	}

	columns[colNVLinkStatus] = nvlinkStatus(device)
	if symbols[symNvLinkInfo] {
		if info, ret := device.GetNvLinkInfo().V2(); ret == nvml.SUCCESS {
			columns[colGPUNVLinkFirmwareVersion] = nvlinkFirmwareVersions(&info.FirmwareInfo)
		}
	}
	return columns
}

// applyFabricInfo sets the fabric columns as nvidia-smi's fabric.* fields print them.
// Status, clique and cluster mean something only once fabric registration completed.
func applyFabricInfo(columns map[string]string, state uint8, status nvml.Return, cliqueID uint32, clusterUUID [16]uint8) {
	columns[colFabricState] = fabricStateName(state)
	if state != nvml.GPU_FABRIC_STATE_COMPLETED {
		return
	}
	columns[colFabricStatus] = status.Error()
	columns[colFabricCliqueID] = strconv.FormatUint(uint64(cliqueID), 10)
	columns[colFabricClusterUUID] = formatUUID(clusterUUID)
}

func fabricStateName(state uint8) string {
	switch state {
	case nvml.GPU_FABRIC_STATE_NOT_SUPPORTED:
		return "Not Supported"
	case nvml.GPU_FABRIC_STATE_NOT_STARTED:
		return "Not Started"
	case nvml.GPU_FABRIC_STATE_IN_PROGRESS:
		return "In Progress"
	case nvml.GPU_FABRIC_STATE_COMPLETED:
		return "Completed"
	default:
		return "Unknown"
	}
}

// architectureName prints an NVML architecture as nvidia-smi's product_architecture.
func architectureName(arch nvml.DeviceArchitecture) string {
	switch arch {
	case nvml.DEVICE_ARCH_KEPLER:
		return "Kepler"
	case nvml.DEVICE_ARCH_MAXWELL:
		return "Maxwell"
	case nvml.DEVICE_ARCH_PASCAL:
		return "Pascal"
	case nvml.DEVICE_ARCH_VOLTA:
		return "Volta"
	case nvml.DEVICE_ARCH_TURING:
		return "Turing"
	case nvml.DEVICE_ARCH_AMPERE:
		return "Ampere"
	case nvml.DEVICE_ARCH_ADA:
		return "Ada Lovelace"
	case nvml.DEVICE_ARCH_HOPPER:
		return "Hopper"
	case nvml.DEVICE_ARCH_BLACKWELL:
		return "Blackwell"
	case nvml.DEVICE_ARCH_RUBIN:
		return "Rubin"
	default:
		return "Unknown"
	}
}

// brandName prints an NVML brand as nvidia-smi's product_brand.
func brandName(brand nvml.BrandType) string {
	switch brand {
	case nvml.BRAND_QUADRO:
		return "Quadro"
	case nvml.BRAND_TESLA:
		return "Tesla"
	case nvml.BRAND_NVS:
		return "NVS"
	case nvml.BRAND_GRID:
		return "Grid"
	case nvml.BRAND_GEFORCE:
		return "GeForce"
	case nvml.BRAND_TITAN:
		return "Titan"
	case nvml.BRAND_NVIDIA_VAPPS:
		return "NVIDIA Virtual Applications"
	case nvml.BRAND_NVIDIA_VPC:
		return "NVIDIA Virtual PC"
	case nvml.BRAND_NVIDIA_VCS:
		return "NVIDIA Virtual Compute Server"
	case nvml.BRAND_NVIDIA_VWS:
		return "NVIDIA RTX Virtual Workstation"
	case nvml.BRAND_NVIDIA_CLOUD_GAMING:
		return "NVIDIA Cloud Gaming"
	case nvml.BRAND_QUADRO_RTX:
		return "Quadro RTX"
	case nvml.BRAND_NVIDIA_RTX:
		return "NVIDIA RTX"
	case nvml.BRAND_NVIDIA:
		return "NVIDIA"
	case nvml.BRAND_GEFORCE_RTX:
		return "GeForce RTX"
	case nvml.BRAND_TITAN_RTX:
		return "Titan RTX"
	default:
		return "Unknown"
	}
}

type nvlinkLink struct {
	Link  int    `json:"link"`
	State string `json:"state"`
}

// nvlinkStatus returns the GPU's NVLink link states as a JSON array ordered by
// link, e.g. [{"link":0,"state":"active"}], or empty when the GPU has no NVLink.
func nvlinkStatus(device nvml.Device) string {
	var links []nvlinkLink
	for link := 0; link < nvml.NVLINK_MAX_LINKS; link++ {
		state, ret := device.GetNvLinkState(link)
		if ret != nvml.SUCCESS {
			continue
		}
		name := "inactive"
		if state == nvml.FEATURE_ENABLED {
			name = "active"
		}
		links = append(links, nvlinkLink{Link: link, State: name})
	}
	return formatNVLinkStatus(links)
}

func formatNVLinkStatus(links []nvlinkLink) string {
	if len(links) == 0 {
		return ""
	}
	sort.Slice(links, func(i, j int) bool { return links[i].Link < links[j].Link })
	data, err := json.Marshal(links)
	if err != nil {
		return ""
	}
	return string(data)
}

// nvlinkFirmwareVersions prints the GPU's NVLink firmware versions as
// major.minor.subminor, comma-separated and sorted when they differ.
func nvlinkFirmwareVersions(info *nvml.NvlinkFirmwareInfo) string {
	n := int(info.NumValidEntries)
	if n > len(info.FirmwareVersion) {
		n = len(info.FirmwareVersion)
	}
	seen := map[string]bool{}
	var versions []string
	for _, v := range info.FirmwareVersion[:n] {
		version := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.SubMinor)
		if !seen[version] {
			seen[version] = true
			versions = append(versions, version)
		}
	}
	sort.Strings(versions)
	return strings.Join(versions, ",")
}

// formatUUID prints 16 bytes as a lowercase 8-4-4-4-12 UUID, or empty when all are zero.
func formatUUID(b [16]uint8) string {
	zero := true
	for _, c := range b {
		if c != 0 {
			zero = false
			break
		}
	}
	if zero {
		return ""
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// int8String converts a NUL-terminated C char array to a string.
func int8String(chars []int8) string {
	buf := make([]byte, 0, len(chars))
	for _, c := range chars {
		if c == 0 {
			break
		}
		buf = append(buf, byte(c))
	}
	return strings.TrimSpace(string(buf))
}
