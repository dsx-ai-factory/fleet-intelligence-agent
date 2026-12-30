// SPDX-FileCopyrightText: Copyright (c) 2024, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package prof

import (
	"errors"
	"strings"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
)

// fieldValidator checks if profiling fields are supported by the GPU hardware
type fieldValidator struct {
	err             error
	dcpSupported    bool // Whether DCP is supported at all
	supportedFields map[uint]bool
}

// newFieldValidator creates validator for a specific GPU device
// Returns partial validator even on errors (graceful degradation)
func newFieldValidator(deviceID uint) *fieldValidator {
	v := &fieldValidator{
		supportedFields: make(map[uint]bool),
		dcpSupported:    false,
	}

	// Query hardware-supported metric groups
	// This checks if the GPU hardware supports profiling metrics
	groups, err := dcgm.GetSupportedMetricGroups(deviceID)
	if err != nil {
		v.err = err
		// EXPECTED on:
		// - Consumer GPUs (RTX series)
		// - When profiling module not loaded
		// - When hostengine doesn't support profiling
		log.Logger.Infow("DCP metrics not available on device",
			"deviceID", deviceID,
			"error", err,
			"impact", "profiling metrics disabled")
		return v // Return validator with dcpSupported=false
	}

	v.dcpSupported = true
	for _, group := range groups {
		for _, fieldID := range group.FieldIds {
			v.supportedFields[fieldID] = true
		}
	}

	log.Logger.Infow("DCP support detected",
		"deviceID", deviceID,
		"supportedFields", len(v.supportedFields))

	return v
}

// validateFields filters profiling fields based on hardware support
// Returns only fields that are supported by the GPU hardware
func (v *fieldValidator) validateFields(fields []dcgm.Short) []dcgm.Short {
	// If DCP is not supported at all, return empty list
	if !v.dcpSupported {
		return []dcgm.Short{}
	}

	// Filter fields to only those supported by hardware
	var validFields []dcgm.Short
	for _, field := range fields {
		if v.supportedFields[uint(field)] {
			validFields = append(validFields, field)
		}
	}

	return validFields
}

// profilingUnsupported recognizes optional capability failures, not connection loss.
func profilingUnsupported(err error) bool {
	var native *dcgm.Error
	if errors.As(err, &native) {
		switch native.Code {
		case dcgm.DCGM_ST_NOT_SUPPORTED, dcgm.DCGM_ST_GPU_NOT_SUPPORTED,
			dcgm.DCGM_ST_MODULE_NOT_LOADED, dcgm.DCGM_ST_PROFILING_NOT_SUPPORTED:
			return true
		}
	}
	message := strings.TrimPrefix(err.Error(), "error getting supported metric groups: ")
	return message == "Feature not supported" || message == "This request is serviced by a module of DCGM that is not currently loaded"
}
