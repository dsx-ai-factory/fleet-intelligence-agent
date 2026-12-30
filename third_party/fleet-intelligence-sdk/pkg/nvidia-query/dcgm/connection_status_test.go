// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// connection_status_test.go verifies compatible dependency-health diagnostics.
package dcgm

import (
	"errors"
	"fmt"
	"testing"

	godcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// statusFixedInstance provides the fixed-instance availability contract without
// accessing native DCGM state.
type statusFixedInstance struct {
	Instance
	exists bool
}

func (i *statusFixedInstance) DCGMExists() bool { return i.exists }

// statusManagedInstance reports a retained failure independently of whether a
// previous native owner was initialized.
type statusManagedInstance struct {
	Instance
	err error
}

func (i *statusManagedInstance) ConnectionError() error { return i.err }

// TestConnectionErrorUsesManagedFailure distinguishes an unavailable dependency
// from an initialized owner's cached presence flag.
func TestConnectionErrorUsesManagedFailure(t *testing.T) {
	outage := errors.Join(ErrDCGMUnavailable, errors.New("Host engine connection invalid/disconnected"))
	for _, test := range []struct {
		name string
		inst Instance
		want error
	}{
		{name: "nil", want: ErrDCGMUnavailable},
		{name: "fixed unavailable", inst: NewNoOp(), want: ErrDCGMUnavailable},
		{name: "fixed initialized", inst: &statusFixedInstance{exists: true}},
		{name: "managed failed owner", inst: &statusManagedInstance{
			Instance: &statusFixedInstance{exists: true}, err: outage,
		}, want: outage},
		{name: "managed recovered owner", inst: &statusManagedInstance{Instance: NewNoOp()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ConnectionError(test.inst)
			if test.want != nil {
				require.ErrorIs(t, err, test.want)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestErrorDetailsPreservesConnectionStatus covers native typed errors and the
// known text wrappers that discard DCGM's return code.
func TestErrorDetailsPreservesConnectionStatus(t *testing.T) {
	connection := &godcgm.Error{Code: godcgm.DCGM_ST_CONNECTION_NOT_VALID}
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "typed", err: connection},
		{name: "wrapped typed", err: fmt.Errorf("read fields: %w", connection)},
		{name: "connect wrapper", err: errors.New("error connecting to nv-hostengine: Host engine connection invalid/disconnected")},
		{name: "numeric wrapper", err: errors.New("DCGM request failed with error code -21")},
		{name: "unavailable wrapped native", err: errors.Join(ErrDCGMUnavailable, connection)},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, map[string]string{
				"dcgm_state":      "unavailable",
				"dcgm_error_code": "-21",
				"dcgm_error_name": "DCGM_ST_CONNECTION_NOT_VALID",
			}, ErrorDetails(test.err))
		})
	}
}

// TestErrorDetailsClassifiesTimeoutAsUnavailable keeps timeouts on the existing
// degraded dependency path without introducing a new backend health value.
func TestErrorDetailsClassifiesTimeoutAsUnavailable(t *testing.T) {
	err := fmt.Errorf("health check: %w", &godcgm.Error{Code: godcgm.DCGM_ST_TIMEOUT})
	assert.Equal(t, map[string]string{
		"dcgm_state":      "unavailable",
		"dcgm_error_code": "-11",
		"dcgm_error_name": "DCGM_ST_TIMEOUT",
	}, ErrorDetails(err))
}

// TestErrorDetailsDoesNotMislabelHardwareFailures preserves hardware-health
// classification instead of reporting every DCGM failure as a lost connection.
func TestErrorDetailsDoesNotMislabelHardwareFailures(t *testing.T) {
	assert.Equal(t, map[string]string{
		"dcgm_error_code": "-18",
		"dcgm_error_name": "DCGM_ST_GPU_IS_LOST",
	}, ErrorDetails(&godcgm.Error{Code: godcgm.DCGM_ST_GPU_IS_LOST}))
	assert.Nil(t, ErrorDetails(nil))
	assert.Nil(t, ErrorDetails(errors.New("unknown collection failure")))
}

// TestErrorDetailsAreStableDuringAnOutage excludes retry counters and timestamps
// that would create a new backend alert-history entry on every export.
func TestErrorDetailsAreStableDuringAnOutage(t *testing.T) {
	err := errors.Join(ErrDCGMUnavailable, &godcgm.Error{Code: godcgm.DCGM_ST_CONNECTION_NOT_VALID})
	first := ErrorDetails(err)
	for range 3 {
		assert.Equal(t, first, ErrorDetails(err))
	}
	assert.NotContains(t, first, "retry_count")
	assert.NotContains(t, first, "last_retry_at")
	assert.NotContains(t, first, "last_error_at")
}

func TestAppendDCGMErrorTypePreservesWrappedNativeStatus(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{name: "typed", err: &godcgm.Error{Code: godcgm.DCGM_ST_CONNECTION_NOT_VALID}, want: "CONNECTION_NOT_VALID"},
		{name: "connect wrapper", err: errors.New("error connecting to nv-hostengine: Host engine connection invalid/disconnected"), want: "CONNECTION_NOT_VALID"},
		{name: "numeric wrapper", err: errors.New("DCGM request failed with error code -11"), want: "TIMEOUT"},
		{name: "unknown", err: errors.New("unknown collection failure")},
		{name: "nil"},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := "collection failed"
			if test.want != "" {
				want += " (dcgm_error=" + test.want + ")"
			}
			assert.Equal(t, want, AppendDCGMErrorType("collection failed", test.err))
		})
	}
}
