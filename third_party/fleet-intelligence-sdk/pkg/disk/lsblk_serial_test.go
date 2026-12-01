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

package disk

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	apiv1 "github.com/NVIDIA/fleet-intelligence-sdk/api/v1"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
)

// consumedLsblkColumns is the set of columns some consumer actually reads.
//
// The disk component exports its whole check result as OTLP log attributes, so
// a collected column can reach the backend. Requesting a column that nothing
// reads is therefore a privacy bug, not just dead weight.
var consumedLsblkColumns = map[string]bool{
	"NAME":       true, // device identity, filters, hierarchy
	"TYPE":       true, // disk/part filters, inventory
	"SIZE":       true, // inventory, usage
	"WWN":        true, // inventory contract
	"MODEL":      true, // CSV export
	"MOUNTPOINT": true, // inventory, usage
	"FSTYPE":     true, // inventory, usage
	"FSUSED":     true, // used bytes
	"PARTUUID":   true, // inventory contract
}

// lsblkOutputColumns returns the column list carried by an lsblk flag string.
func lsblkOutputColumns(t *testing.T, flags string) []string {
	t.Helper()

	const marker = "--output "
	idx := strings.Index(flags, marker)
	require.GreaterOrEqual(t, idx, 0, "lsblk flags must carry an --output list: %q", flags)

	cols := flags[idx+len(marker):]
	if space := strings.IndexByte(cols, ' '); space >= 0 {
		cols = cols[:space]
	}
	return strings.Split(cols, ",")
}

// TestLsblkFlagsRequestOnlyConsumedColumns pins the lsblk allowlist. A new
// column must have a reader before it is requested, and SERIAL must never
// come back: a drive serial number identifies one physical unit and no
// Fleet Intelligence contract needs it.
func TestLsblkFlagsRequestOnlyConsumedColumns(t *testing.T) {
	t.Parallel()

	for name, flags := range map[string]string{
		"lsblkFlags":       lsblkFlags,
		"lsblkFlagsLegacy": lsblkFlagsLegacy,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cols := lsblkOutputColumns(t, flags)

			for _, col := range cols {
				assert.Truef(t, consumedLsblkColumns[col],
					"%s requests %q, which no consumer reads", name, col)
			}
			for col := range consumedLsblkColumns {
				if col == "FSUSED" && name == "lsblkFlagsLegacy" {
					continue // util-linux < 2.33 has no FSUSED column
				}
				assert.Contains(t, cols, col, "%s must still request %q", name, col)
			}
			assert.NotContains(t, cols, "SERIAL", "%s must never request drive serial numbers", name)
		})
	}
}

// TestParseLsblkJSONDropsSerial proves that even if an lsblk build emits a
// serial column, the parser does not surface it in the device model or in the
// JSON that the disk component exports as log attributes.
func TestParseLsblkJSONDropsSerial(t *testing.T) {
	t.Parallel()

	const serial = "S3Z9NX0M123456"
	const out = `{"blockdevices":[{"name":"/dev/nvme0n1","type":"disk","size":1024,` +
		`"serial":"` + serial + `","wwn":"eui.0025385b71b2c0e5",` +
		`"model":"SAMSUNG MZQL2960HCJR-00A07","mountpoint":"/","fstype":"ext4"}]}`

	devs, err := parseLsblkJSON(context.Background(), []byte(out))
	require.NoError(t, err)
	require.Len(t, devs, 1)
	assert.Equal(t, "eui.0025385b71b2c0e5", devs[0].WWN)
	assert.Empty(t, devs[0].Serial)

	raw, err := json.Marshal(devs[0])
	require.NoError(t, err)
	assert.NotContains(t, string(raw), serial)
	assert.NotContains(t, string(raw), `"serial"`)
}

// TestParseLsblkPairsDropsSerial covers the legacy --pairs parser.
func TestParseLsblkPairsDropsSerial(t *testing.T) {
	t.Parallel()

	const serial = "WD-ABC12345"
	const out = `NAME="/dev/sda" TYPE="disk" SIZE="137438953472" SERIAL="` + serial + `" ` +
		`WWN="0x50014ee2b8f0a1b2" MODEL="WDC WD140EDGZ" ` +
		`MOUNTPOINT="/data" FSTYPE="ext4" FSUSED="1073741824" PARTUUID="abcd-01"`

	devs, err := parseLsblkPairs(context.Background(), []byte(out))
	require.NoError(t, err)
	require.Len(t, devs, 1)
	assert.Equal(t, "0x50014ee2b8f0a1b2", devs[0].WWN)
	assert.Empty(t, devs[0].Serial)

	raw, err := json.Marshal(devs[0])
	require.NoError(t, err)
	assert.NotContains(t, string(raw), serial)
}

func TestDeprecatedDiskFieldsStayOutOfJSON(t *testing.T) {
	for _, device := range []any{
		&BlockDevice{Rota: CustomBool{true}, Serial: "sn", Vendor: "v", Rev: "r", Model: "m"},
		&FlattenedBlockDevice{Rota: true, Serial: "sn", Vendor: "v", Rev: "r", Model: "m"},
		&apiv1.MachineDiskDevice{Rota: true, Serial: "sn", Vendor: "v", Rev: "r", Model: "m"},
	} {
		raw, err := json.Marshal(device)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(raw, &fields))
		assert.Equal(t, "m", fields["model"])
		for _, key := range []string{"rota", "serial", "vendor", "rev"} {
			assert.NotContains(t, fields, key, "%T", device)
		}
	}
}

func TestLsblkDiagnosticsOmitCommandOutput(t *testing.T) {
	const secret = "PRIVATE-DRIVE-SERIAL"
	const stub = `#!/bin/sh
if [ "$1" = --version ]; then
	printf '%s\n' 'lsblk 2.37'
else
	printf '%s\n' "$LSBLK_STDOUT"
	printf '%s\n' "$LSBLK_STDERR" >&2
fi
`
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lsblk"), []byte(stub), 0700))
	t.Setenv("PATH", dir)
	t.Setenv("LSBLK_STDERR", secret)

	logFile := filepath.Join(dir, "collector.log")
	cfg := log.DefaultLoggerConfig()
	cfg.Level.SetLevel(zapcore.DebugLevel)
	cfg.OutputPaths = []string{logFile}
	oldLogger := log.Logger
	log.Logger = log.CreateLoggerWithConfig(cfg)
	t.Cleanup(func() { log.Logger = oldLogger })

	t.Setenv("LSBLK_STDOUT", `{"blockdevices":[{"name":"sda","serial":"`+secret+`"}]}`)
	devices, err := GetBlockDevicesWithLsblk(t.Context(), WithDeviceType(func(string) bool { return false }))
	require.NoError(t, err)
	assert.Empty(t, devices)

	t.Setenv("LSBLK_STDOUT", `{"blockdevices":[{"serial":"`+secret+`"}`)
	_, err = GetBlockDevicesWithLsblk(t.Context())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), secret)

	require.NoError(t, log.Logger.Sync())
	data, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.Contains(t, string(data), "no block device found")
	assert.NotContains(t, string(data), secret)
}
