// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package power

import (
	"context"
	"testing"

	"github.com/NVIDIA/fleet-intelligence-sdk/components"
	"github.com/NVIDIA/fleet-intelligence-sdk/components/accelerator/nvidia/dcgm/internal/testutil"
	nvidiadcgm "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm"
	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
)

func TestCheckMetricLifecycle(t *testing.T) {
	testutil.CheckMetricLifecycle(t, func(ctx context.Context, cancel context.CancelFunc, instance nvidiadcgm.Instance, health *nvidiadcgm.HealthCache, reader nvidiadcgm.FieldValueReader) components.Component {
		return &component{ctx: ctx, cancel: cancel, dcgmInstance: instance, dcgmHealthCache: health, dcgmFieldValueCache: reader}
	}, testutil.MetricField{ID: dcgm.DCGM_FI_DEV_POWER_VIOLATION, Name: "dcgm_fi_dev_power_violation", Counter: true},
		testutil.MetricField{ID: dcgm.DCGM_FI_DEV_RELIABILITY_VIOLATION, Name: "dcgm_fi_dev_reliability_violation", Counter: true})
}
