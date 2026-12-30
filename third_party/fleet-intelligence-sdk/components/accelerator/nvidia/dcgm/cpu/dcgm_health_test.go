// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cpu

import (
	"context"
	"fmt"
	"testing"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"
)

func TestDCGMHealthNativeCPUReadFailurePreservesSeverityAndCode(t *testing.T) {
	for _, test := range []struct {
		native *dcgm.Error
		health apiv1.HealthStateType
	}{
		{native: &dcgm.Error{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID}, health: apiv1.HealthStateTypeDegraded},
		{native: &dcgm.Error{Code: dcgm.DCGM_ST_TIMEOUT}, health: apiv1.HealthStateTypeDegraded},
		{native: &dcgm.Error{Code: dcgm.DCGM_ST_GPU_IS_LOST}, health: apiv1.HealthStateTypeUnhealthy},
	} {
		t.Run(fmt.Sprint(test.native.Code), func(t *testing.T) {
			comp, err := New(&components.GPUdInstance{RootCtx: context.Background(), GPUHardwarePresent: true, DCGMInstance: &mockDCGMInstance{dcgmExists: true}})
			require.NoError(t, err)
			c := comp.(*component)
			t.Cleanup(func() { c.cpuGroupHandle = dcgm.GroupHandle{}; require.NoError(t, c.Close()) })
			c.fieldSetupComplete = true
			c.cpuEntities = []uint{0}
			c.cpuGroupHandle.SetHandle(1)
			failure := fmt.Errorf("native read failed: %w", test.native)
			c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) { return nil, failure }
			result := c.Check()
			require.Equal(t, test.health, result.HealthStateType())
			require.ErrorIs(t, result.(*checkResult).err, failure)
			state := result.HealthStates()[0]
			require.Equal(t, failure.Error(), state.Error)
			require.Equal(t, fmt.Sprint(test.native.Code), state.ExtraInfo["dcgm_error_code"])
			c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) { return nil, nil }
			require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType())
		})
	}
}
