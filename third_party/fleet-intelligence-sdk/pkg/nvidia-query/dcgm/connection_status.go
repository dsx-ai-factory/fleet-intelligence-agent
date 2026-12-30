// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// connection_status.go exposes dependency failures through the existing health envelope.
package dcgm

import (
	"errors"
	"strconv"

	godcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
)

// ErrDCGMUnavailable identifies an unavailable DCGM dependency, independently of its cause.
var ErrDCGMUnavailable = errors.New("DCGM unavailable")

// ConnectionError returns the current connection failure without performing native work.
// Fixed instances and test doubles retain their existing DCGMExists contract.
func ConnectionError(inst Instance) error {
	if inst == nil {
		return ErrDCGMUnavailable
	}
	if provider, ok := inst.(interface{ ConnectionError() error }); ok {
		return provider.ConnectionError()
	}
	if !inst.DCGMExists() {
		return ErrDCGMUnavailable
	}
	return nil
}

// ErrorDetails returns stable diagnostic fields for the existing health ExtraInfo map.
// Retry counters and changing timestamps are deliberately excluded because backend
// alert comparison treats each changed field as a new history entry.
func ErrorDetails(err error) map[string]string {
	if err == nil {
		return nil
	}
	details := make(map[string]string)
	if errors.Is(err, ErrDCGMUnavailable) {
		details["dcgm_state"] = "unavailable"
	}
	if code, ok := dcgmErrorCode(err); ok {
		details["dcgm_error_code"] = strconv.FormatInt(int64(code), 10)
		if name := dcgmErrorTypeString(code); name != "" {
			details["dcgm_error_name"] = "DCGM_ST_" + name
		}
		switch code {
		case godcgm.DCGM_ST_CONNECTION_NOT_VALID, godcgm.DCGM_ST_NOT_CONFIGURED,
			godcgm.DCGM_ST_NOT_WATCHED, godcgm.DCGM_ST_TIMEOUT:
			details["dcgm_state"] = "unavailable"
		}
	}
	if len(details) == 0 {
		return nil
	}
	return details
}
