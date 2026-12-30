// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package prof

import (
	"context"
	"fmt"
	"testing"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"
)

func TestDCGMHealthNativeProfilingReadFailurePreservesCode(t *testing.T) {
	for _, native := range []*dcgm.Error{{Code: dcgm.DCGM_ST_CONNECTION_NOT_VALID}, {Code: dcgm.DCGM_ST_TIMEOUT}} {
		t.Run(fmt.Sprint(native.Code), func(t *testing.T) {
			comp, err := New(&components.GPUdInstance{RootCtx: context.Background(), GPUHardwarePresent: true, DCGMInstance: &mockDCGMInstance{dcgmExists: true, devices: []nvidiadcgm.DeviceInfo{{ID: 0, UUID: "health-test"}}}})
			require.NoError(t, err)
			c := comp.(*component)
			t.Cleanup(func() { require.NoError(t, c.Close()) })
			c.fieldSetupComplete = true
			c.watchedFields = []dcgm.Short{dcgm.DCGM_FI_PROF_SM_ACTIVE}
			failure := fmt.Errorf("native read failed: %w", native)
			c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) { return nil, failure }
			result := c.Check()
			require.Equal(t, apiv1.HealthStateTypeDegraded, result.HealthStateType())
			require.ErrorIs(t, result.(*checkResult).err, failure)
			state := result.HealthStates()[0]
			require.Equal(t, failure.Error(), state.Error)
			require.Equal(t, fmt.Sprint(native.Code), state.ExtraInfo["dcgm_error_code"])
			c.readFields = func(dcgm.Field_Entity_Group, uint, []dcgm.Short) ([]dcgm.FieldValue_v1, error) { return nil, nil }
			require.Equal(t, apiv1.HealthStateTypeHealthy, c.Check().HealthStateType())
		})
	}
}
