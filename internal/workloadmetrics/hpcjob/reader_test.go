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

package hpcjob

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
)

// captureWarnings routes the package logger to a file for the duration of the
// test and returns a function that decodes the warnings written so far.
func captureWarnings(t *testing.T) func() []map[string]any {
	t.Helper()
	logFile := filepath.Join(t.TempDir(), "agent.log")
	previous := log.Logger
	log.Logger = log.CreateLoggerWithLumberjack(logFile, 1, zapcore.WarnLevel)
	t.Cleanup(func() { log.Logger = previous })

	return func() []map[string]any {
		t.Helper()
		contents, err := os.ReadFile(logFile)
		if os.IsNotExist(err) {
			return nil
		}
		require.NoError(t, err)
		var entries []map[string]any
		for _, line := range bytes.Split(bytes.TrimSpace(contents), []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			var entry map[string]any
			require.NoError(t, json.Unmarshal(line, &entry))
			entries = append(entries, entry)
		}
		return entries
	}
}

func TestFileReaderDCGMIndex(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), []byte("123\n456\n123\n\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "GPU-2cf69c7e-0d83-51f3-6d41-d3f7a6b08cb7"), []byte("789\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "2.1"), []byte("789\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "2.invalid"), []byte("ignored\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "2.1.0"), []byte("ignored\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "GPU-not-a-uuid"), []byte("ignored\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "not-a-gpu"), []byte("ignored\n"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "3"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(dir, "0"), filepath.Join(dir, "4")))

	mapping, err := NewFileReader(dir, GPUIdentifierDCGMIndex).Read()
	require.NoError(t, err)
	require.ElementsMatch(t, Mapping{
		{PhysicalGPUIdentifier: "0", JobIDs: []string{"123", "456"}},
		{PhysicalGPUIdentifier: "2", GPUInstanceID: "1", JobIDs: []string{"789"}},
	}, mapping)
}

func TestFileReaderUUID(t *testing.T) {
	dir := t.TempDir()
	const uuid = "GPU-2cf69c7e-0d83-51f3-6d41-d3f7a6b08cb7"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), []byte("ignored\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, uuid), []byte("123\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, uuid+".3"), []byte("456\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, uuid+".invalid"), []byte("ignored\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "MIG-2cf69c7e-0d83-51f3-6d41-d3f7a6b08cb7"), []byte("ignored\n"), 0o600))

	mapping, err := NewFileReader(dir, GPUIdentifierUUID).Read()
	require.NoError(t, err)
	require.ElementsMatch(t, Mapping{
		{PhysicalGPUIdentifier: uuid, JobIDs: []string{"123"}},
		{PhysicalGPUIdentifier: uuid, GPUInstanceID: "3", JobIDs: []string{"456"}},
	}, mapping)
}

func TestFileReaderUnsupportedGPUIdentifierIgnoresAllFiles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), []byte("123\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "GPU-2cf69c7e-0d83-51f3-6d41-d3f7a6b08cb7"), []byte("456\n"), 0o600))

	mapping, err := NewFileReader(dir, GPUIdentifierType("invalid")).Read()
	require.NoError(t, err)
	require.Empty(t, mapping)
}

func TestFileReaderMissingDirectory(t *testing.T) {
	mapping, err := NewFileReader(filepath.Join(t.TempDir(), "missing"), GPUIdentifierDCGMIndex).Read()
	require.NoError(t, err)
	require.Empty(t, mapping)
}

func TestReadJobIDsRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "target"), []byte("123\n"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(dir, "target"), filepath.Join(dir, "0")))

	directory, err := os.Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, directory.Close()) })

	_, err = readJobIDs(directory, "0")
	require.Error(t, err)
}

func TestReadJobIDsRejectsPathTraversal(t *testing.T) {
	directory, err := os.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, directory.Close()) })

	_, err = readJobIDs(directory, "../mapping")
	require.ErrorContains(t, err, "invalid mapping filename")
}

func TestFileReaderSkipsInvalidUTF8JobID(t *testing.T) {
	dir := t.TempDir()
	contents := append([]byte{0xff, '\n'}, []byte("123\n")...)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), contents, 0o600))

	mapping, err := NewFileReader(dir, GPUIdentifierDCGMIndex).Read()
	require.NoError(t, err)
	require.Equal(t, Mapping{{PhysicalGPUIdentifier: "0", JobIDs: []string{"123"}}}, mapping)
}

func TestFileReaderRejectsTooManyJobIDsForGPU(t *testing.T) {
	dir := t.TempDir()
	var contents strings.Builder
	for i := 1; i <= maxJobIDsPerMapping+1; i++ {
		fmt.Fprintln(&contents, i)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), []byte(contents.String()), 0o600))

	mapping, err := NewFileReader(dir, GPUIdentifierDCGMIndex).Read()
	require.NoError(t, err)
	require.Empty(t, mapping)
}

func TestFileReaderIgnoresZeroJobID(t *testing.T) {
	dir := t.TempDir()
	// A Slurm epilog following the dcgm-exporter convention writes "0" when
	// the job ends, so the GPU is idle.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), []byte("0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "1"), []byte("0\n123\n 0 \n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "2.1"), []byte("0"), 0o600))
	// Only an exact "0" is the idle marker.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "3"), []byte("00\n0_1\n"), 0o600))

	mapping, err := NewFileReader(dir, GPUIdentifierDCGMIndex).Read()
	require.NoError(t, err)
	require.ElementsMatch(t, Mapping{
		{PhysicalGPUIdentifier: "1", JobIDs: []string{"123"}},
		{PhysicalGPUIdentifier: "3", JobIDs: []string{"00", "0_1"}},
	}, mapping)
}

func TestFileReaderZeroJobIDDoesNotCountTowardLimit(t *testing.T) {
	dir := t.TempDir()
	var contents strings.Builder
	want := make([]string, 0, maxJobIDsPerMapping)
	for i := 0; i <= maxJobIDsPerMapping; i++ {
		fmt.Fprintln(&contents, i)
		if i > 0 {
			want = append(want, fmt.Sprint(i))
		}
	}
	sort.Strings(want)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), []byte(contents.String()), 0o600))

	mapping, err := NewFileReader(dir, GPUIdentifierDCGMIndex).Read()
	require.NoError(t, err)
	require.Equal(t, Mapping{{PhysicalGPUIdentifier: "0", JobIDs: want}}, mapping)
}

func TestFileReaderWarnsAboutSkippedMappingFiles(t *testing.T) {
	warnings := captureWarnings(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), []byte("123\n"), 0o600))
	var tooManyJobIDs strings.Builder
	for i := 1; i <= maxJobIDsPerMapping+1; i++ {
		fmt.Fprintln(&tooManyJobIDs, i)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "1"), []byte(tooManyJobIDs.String()), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "2"), bytes.Repeat([]byte("1\n"), maxMappingFileSize/2+1), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "3"), 0o700))

	mapping, err := NewFileReader(dir, GPUIdentifierDCGMIndex).Read()
	require.NoError(t, err)
	require.Equal(t, Mapping{{PhysicalGPUIdentifier: "0", JobIDs: []string{"123"}}}, mapping)

	reasons := make(map[string]string)
	for _, entry := range warnings() {
		require.Equal(t, "warn", entry["level"])
		require.Equal(t, "skipped HPC job mapping file", entry["msg"])
		mappingFile, ok := entry["mappingFile"].(string)
		require.True(t, ok, "warning has no mappingFile: %v", entry)
		reason, ok := entry["error"].(string)
		require.True(t, ok, "warning has no error: %v", entry)
		require.NotContains(t, reasons, mappingFile)
		reasons[mappingFile] = reason
	}
	require.Len(t, reasons, 3)
	require.Contains(t, reasons["1"], "unique job IDs")
	require.Contains(t, reasons["2"], "bytes")
	require.Contains(t, reasons["3"], "not a regular file")
}

func TestFileReaderDoesNotWarnAboutIdleMapping(t *testing.T) {
	warnings := captureWarnings(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "0"), []byte("0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "1"), []byte("123\n"), 0o600))

	mapping, err := NewFileReader(dir, GPUIdentifierDCGMIndex).Read()
	require.NoError(t, err)
	require.Equal(t, Mapping{{PhysicalGPUIdentifier: "1", JobIDs: []string{"123"}}}, mapping)
	require.Empty(t, warnings())
}
