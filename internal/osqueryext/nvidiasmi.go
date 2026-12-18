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
	"encoding/xml"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// nvidiaSMITimeout bounds one nvidia-smi -q -x run.
const nvidiaSMITimeout = 30 * time.Second

// collectNvidiaSMI runs nvidia-smi -q -x once and returns the two columns no NVML
// or DCGM API exposes: gpu_part_number and gpu_fru_part_number. A missing
// nvidia-smi returns no rows and no error.
func collectNvidiaSMI(ctx context.Context, path string) (gpuRows, error) {
	bin, err := exec.LookPath(path)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, nvidiaSMITimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-q", "-x").Output()
	if err != nil {
		return nil, fmt.Errorf("%s -q -x: %w", bin, err)
	}
	return parseNvidiaSMIXML(out)
}

type nvidiaSMILog struct {
	GPUs []nvidiaSMIGPU `xml:"gpu"`
}

type nvidiaSMIGPU struct {
	UUID             string `xml:"uuid"`
	GPUPartNumber    string `xml:"gpu_part_number"`
	GPUFRUPartNumber string `xml:"gpu_fru_part_number"`
}

func parseNvidiaSMIXML(data []byte) (gpuRows, error) {
	var parsed nvidiaSMILog
	if err := xml.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("parse nvidia-smi XML: %w", err)
	}
	rows := gpuRows{}
	for _, gpu := range parsed.GPUs {
		uuid := strings.TrimSpace(gpu.UUID)
		if uuid == "" {
			continue
		}
		rows[uuid] = map[string]string{
			colGPUPartNumber:    cleanValue(gpu.GPUPartNumber),
			colGPUFRUPartNumber: cleanValue(gpu.GPUFRUPartNumber),
		}
	}
	return rows, nil
}
