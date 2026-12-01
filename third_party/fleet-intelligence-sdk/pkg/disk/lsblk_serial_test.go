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
	"slices"
	"strings"
	"testing"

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

	args := strings.Fields(flags)
	idx := slices.Index(args, "--output")
	if idx < 0 || idx+1 == len(args) {
		t.Fatalf("missing --output column list in %q", flags)
	}
	return strings.Split(args[idx+1], ",")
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
			if slices.Contains(cols, "SERIAL") {
				t.Error("lsblk must never request drive serial numbers")
			}

			for _, col := range cols {
				if !consumedLsblkColumns[col] {
					t.Errorf("%s requests %q, which no consumer reads", name, col)
				}
			}
			for col := range consumedLsblkColumns {
				if col == "FSUSED" && name == "lsblkFlagsLegacy" {
					continue // util-linux < 2.33 has no FSUSED column
				}
				if !slices.Contains(cols, col) {
					t.Errorf("%s is missing column %q", name, col)
				}
			}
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
	if err != nil {
		t.Fatal(err)
	}
	checkParsedDiskSerial(t, devs, "eui.0025385b71b2c0e5", serial)
}

// TestParseLsblkPairsDropsSerial covers the legacy --pairs parser.
func TestParseLsblkPairsDropsSerial(t *testing.T) {
	t.Parallel()

	const serial = "WD-ABC12345"
	const out = `NAME="/dev/sda" TYPE="disk" SIZE="137438953472" SERIAL="` + serial + `" ` +
		`WWN="0x50014ee2b8f0a1b2" MODEL="WDC WD140EDGZ" ` +
		`MOUNTPOINT="/data" FSTYPE="ext4" FSUSED="1073741824" PARTUUID="abcd-01"`

	devs, err := parseLsblkPairs(context.Background(), []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	checkParsedDiskSerial(t, devs, "0x50014ee2b8f0a1b2", serial)
}

func checkParsedDiskSerial(t *testing.T, devs BlockDevices, wantWWN, serial string) {
	t.Helper()
	if len(devs) != 1 {
		t.Fatalf("got %d devices, want 1", len(devs))
	}
	if devs[0].WWN != wantWWN {
		t.Errorf("WWN = %q, want %q", devs[0].WWN, wantWWN)
	}

	raw, err := json.Marshal(devs[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), serial) || strings.Contains(string(raw), `"serial"`) {
		t.Error("serialized device includes the drive serial field or its value")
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
	if err := os.WriteFile(filepath.Join(dir, "lsblk"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("LSBLK_STDERR", secret)

	logFile := filepath.Join(dir, "collector.log")
	cfg := log.DefaultLoggerConfig()
	if err := cfg.Level.UnmarshalText([]byte("debug")); err != nil {
		t.Fatal(err)
	}
	cfg.OutputPaths = []string{logFile}
	oldLogger := log.Logger
	log.Logger = log.CreateLoggerWithConfig(cfg)
	t.Cleanup(func() { log.Logger = oldLogger })

	t.Setenv("LSBLK_STDOUT", `{"blockdevices":[{"name":"sda","serial":"`+secret+`"}]}`)
	devices, err := GetBlockDevicesWithLsblk(t.Context(), WithDeviceType(func(string) bool { return false }))
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 0 {
		t.Errorf("got %d devices after filtering, want 0", len(devices))
	}

	t.Setenv("LSBLK_STDOUT", `{"blockdevices":[{"serial":"`+secret+`"}`)
	_, err = GetBlockDevicesWithLsblk(t.Context())
	if err == nil {
		t.Fatal("expected malformed lsblk output to return an error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Error("lsblk error contains the drive serial")
	}

	if err := log.Logger.Sync(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "no block device found") {
		t.Error("missing warning about filtered devices")
	}
	if strings.Contains(string(data), secret) {
		t.Error("lsblk log contains the drive serial")
	}
}
