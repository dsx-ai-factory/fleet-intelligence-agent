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
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const nvidiaSMIXMLFixture = `<?xml version="1.0" ?>
<!DOCTYPE nvidia_smi_log SYSTEM "nvsmi_device_v12.dtd">
<nvidia_smi_log>
	<driver_version>570.86.15</driver_version>
	<gpu id="00000000:18:00.0">
		<product_name>NVIDIA H100 80GB HBM3</product_name>
		<uuid>GPU-a</uuid>
		<board_part_number>692-2G520-0200-000</board_part_number>
		<gpu_part_number>2330-885-A1</gpu_part_number>
		<gpu_fru_part_number>N/A</gpu_fru_part_number>
	</gpu>
	<gpu id="00000000:2A:00.0">
		<uuid> GPU-b </uuid>
		<gpu_part_number>2330-885-A1</gpu_part_number>
		<gpu_fru_part_number>965-2G520-0040-000</gpu_fru_part_number>
	</gpu>
	<gpu id="00000000:3A:00.0">
		<gpu_part_number>no uuid, skipped</gpu_part_number>
	</gpu>
</nvidia_smi_log>
`

func TestParseNvidiaSMIXML(t *testing.T) {
	rows, err := parseNvidiaSMIXML([]byte(nvidiaSMIXMLFixture))
	require.NoError(t, err)
	assert.Equal(t, gpuRows{
		"GPU-a": {colGPUPartNumber: "2330-885-A1", colGPUFRUPartNumber: ""},
		"GPU-b": {colGPUPartNumber: "2330-885-A1", colGPUFRUPartNumber: "965-2G520-0040-000"},
	}, rows)

	_, err = parseNvidiaSMIXML([]byte("<nvidia_smi_log><gpu>"))
	assert.Error(t, err)
}

func TestCollectNvidiaSMIMissingBinary(t *testing.T) {
	rows, err := collectNvidiaSMI(context.Background(), "fleetint-test-no-such-nvidia-smi")
	assert.NoError(t, err, "a missing nvidia-smi isn't an error")
	assert.Empty(t, rows)
}

func TestCollectNvidiaSMIRunsTheBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	fixture := filepath.Join(dir, "smi.xml")
	require.NoError(t, os.WriteFile(fixture, []byte(nvidiaSMIXMLFixture), 0o600))
	bin := filepath.Join(dir, "nvidia-smi")
	script := "#!/bin/sh\n[ \"$1 $2\" = \"-q -x\" ] || exit 9\ncat '" + fixture + "'\n"
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o700))

	rows, err := collectNvidiaSMI(context.Background(), bin)
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	failing := filepath.Join(dir, "failing-smi")
	require.NoError(t, os.WriteFile(failing, []byte("#!/bin/sh\nexit 3\n"), 0o700))
	_, err = collectNvidiaSMI(context.Background(), failing)
	assert.Error(t, err)
}
