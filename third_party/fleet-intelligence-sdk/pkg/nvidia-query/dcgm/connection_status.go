// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// connection_status.go exposes the current native session failure.
package dcgm

import "errors"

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
