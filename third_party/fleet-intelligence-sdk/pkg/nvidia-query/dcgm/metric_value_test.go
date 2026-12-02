// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dcgm

import (
	"encoding/binary"
	"math"
	"testing"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
)

func TestIsValidMetricFieldValue(t *testing.T) {
	t.Parallel()
	integer := dcgm.FieldValue_v1{FieldType: dcgm.DCGM_FT_INT64}
	binary.LittleEndian.PutUint64(integer.Value[:], 42)
	double := func(value float64) dcgm.FieldValue_v1 {
		field := dcgm.FieldValue_v1{FieldType: dcgm.DCGM_FT_DOUBLE}
		binary.LittleEndian.PutUint64(field.Value[:], math.Float64bits(value))
		return field
	}
	failed := integer
	failed.Status = dcgm.DCGM_ST_GPU_IS_LOST
	blank := integer
	binary.LittleEndian.PutUint64(blank.Value[:], uint64(dcgm.DCGM_FT_INT64_BLANK))
	tests := []struct {
		name  string
		field dcgm.FieldValue_v1
		valid bool
	}{
		{name: "integer", field: integer, valid: true},
		{name: "zero", field: double(0), valid: true},
		{name: "double", field: double(1.25), valid: true},
		{name: "negative temperature", field: double(-10), valid: true},
		{name: "failed status with numeric payload", field: failed},
		{name: "integer sentinel", field: blank},
		{name: "double sentinel", field: double(dcgm.DCGM_FT_FP64_NOT_SUPPORTED)},
		{name: "NaN", field: double(math.NaN())},
		{name: "positive infinity", field: double(math.Inf(1))},
		{name: "negative infinity", field: double(math.Inf(-1))},
		{name: "string", field: dcgm.FieldValue_v1{FieldType: dcgm.DCGM_FT_STRING}},
		{name: "unknown type", field: dcgm.FieldValue_v1{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := IsValidMetricFieldValue(test.field); got != test.valid {
				t.Fatalf("IsValidMetricFieldValue() = %v, want %v", got, test.valid)
			}
		})
	}
}
