// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dcgm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	dcgm "github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/stretchr/testify/require"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	dcgmendpoint "github.com/NVIDIA/fleet-intelligence-sdk/pkg/nvidia-query/dcgm/endpoint"
)

func TestInitialInventoryLogsRetryableFieldsWithoutRepeatingOnPolling(t *testing.T) {
	previousLogger := log.Logger
	previousInit, previousGroup := dcgmInitFunc, dcgmNewDefaultGroupFunc
	previousDevices, previousValues := getSupportedDevicesForInventory, getLatestInventoryValues
	t.Cleanup(func() {
		log.Logger = previousLogger
		dcgmInitFunc, dcgmNewDefaultGroupFunc = previousInit, previousGroup
		getSupportedDevicesForInventory, getLatestInventoryValues = previousDevices, previousValues
	})

	path := filepath.Join(t.TempDir(), "inventory.log")
	loggerConfig := log.DefaultLoggerConfig()
	loggerConfig.OutputPaths = []string{path}
	log.Logger = log.CreateLoggerWithConfig(loggerConfig)

	dcgmInitFunc = func(dcgmendpoint.Candidate) (func(), error) { return func() {}, nil }
	dcgmNewDefaultGroupFunc = func(string) (dcgm.GroupHandle, error) { return dcgm.GroupHandle{}, nil }
	getSupportedDevicesForInventory = func() ([]uint, error) { return []uint{1}, nil }
	missingSerial := stringField(1, dcgm.DCGM_FI_DEV_SERIAL, "")
	missingSerial.Status = dcgm.DCGM_ST_NO_DATA
	unsupported := stringField(1, dcgm.DCGM_FI_DEV_NAME, "")
	unsupported.Status = dcgm.DCGM_ST_NOT_SUPPORTED
	unrelated := missingSerial
	unrelated.EntityID = 2
	switchField := missingSerial
	switchField.EntityGroupId = dcgm.FE_SWITCH
	values := []dcgm.FieldValue_v2{
		stringField(1, dcgm.DCGM_FI_DEV_UUID, "GPU-1"), missingSerial,
		int64Field(1, dcgm.DCGM_FI_DEV_FB_TOTAL, dcgm.DCGM_FT_INT64_BLANK),
		unsupported, unrelated, switchField,
	}
	queries := 0
	getLatestInventoryValues = func([]dcgm.GroupEntityPair, []dcgm.Short, uint) ([]dcgm.FieldValue_v2, error) {
		queries++
		return values, nil
	}

	readRetryLogs := func() []map[string]interface{} {
		t.Helper()
		require.NoError(t, log.Logger.Sync())
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		var entries []map[string]interface{}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var entry map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(line), &entry))
			if entry["msg"] == "DCGM inventory field unavailable; will retry" ||
				entry["msg"] == "DCGM device inventory has retryable field failures; will retry" {
				entries = append(entries, entry)
			}
		}
		return entries
	}

	inst, err := newConnectedInstanceAt("inventory-log-test", dcgmendpoint.Candidate{})
	require.NoError(t, err)
	require.True(t, inst.DCGMExists())
	require.Equal(t, "GPU-1", inst.GetDevices()[0].UUID)
	owner := inst.(*instance)
	entries := readRetryLogs()
	require.Len(t, entries, 3, "only the two retryable GPU fields and initial summary are logged")
	fields := make(map[float64]map[string]interface{})
	for _, entry := range entries {
		require.Equal(t, "info", entry["level"])
		if fieldID, ok := entry["fieldID"].(float64); ok {
			require.Equal(t, float64(1), entry["deviceID"])
			fields[fieldID] = entry
		}
	}
	require.Equal(t, float64(dcgm.DCGM_ST_NO_DATA), fields[float64(dcgm.DCGM_FI_DEV_SERIAL)]["status"])
	require.Equal(t, "DCGM_ST_NO_DATA", fields[float64(dcgm.DCGM_FI_DEV_SERIAL)]["reason"])
	require.Equal(t, float64(dcgm.DCGM_ST_OK), fields[float64(dcgm.DCGM_FI_DEV_FB_TOTAL)]["status"])
	require.Equal(t, SentinelBlank.String(), fields[float64(dcgm.DCGM_FI_DEV_FB_TOTAL)]["reason"])

	for range 2 {
		require.NoError(t, owner.enrichDeviceInventoryIfIncomplete())
	}
	require.Equal(t, 3, queries, "incomplete inventory is still retried")
	require.Len(t, readRetryLogs(), 3, "polling must not repeat startup retry details")

	values = []dcgm.FieldValue_v2{
		stringField(1, dcgm.DCGM_FI_DEV_UUID, "GPU-1"),
		stringField(1, dcgm.DCGM_FI_DEV_SERIAL, "recovered"),
		int64Field(1, dcgm.DCGM_FI_DEV_FB_TOTAL, 80*1024),
	}
	require.NoError(t, owner.enrichDeviceInventoryIfIncomplete())
	require.NoError(t, owner.enrichDeviceInventoryIfIncomplete())
	require.Equal(t, 4, queries, "a complete snapshot stops further enrichment queries")
	require.Equal(t, "recovered", inst.GetDevices()[0].Serial)
}
