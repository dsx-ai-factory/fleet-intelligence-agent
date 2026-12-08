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

// Package hpcjob reads scheduler-maintained GPU-to-job mapping files and
// exposes normalized workload attribution metrics.
package hpcjob

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
	"golang.org/x/sys/unix"
)

const (
	maxMappingFileSize = 1 << 20
	maxJobIDLength     = 256
	// maxJobIDsPerMapping bounds the number of identity series one mapping file can create.
	maxJobIDsPerMapping = 16
	// idleJobID is what a Slurm Epilog following the dcgm-exporter convention
	// writes when a job ends. Slurm job IDs start at 1, so it never names a job.
	idleJobID = "0"
)

// GPUIdentifierType selects how mapping filenames identify a GPU.
type GPUIdentifierType string

const (
	GPUIdentifierDCGMIndex GPUIdentifierType = "dcgm_index"
	GPUIdentifierUUID      GPUIdentifierType = "uuid"
)

var (
	numericIdentifierRE = regexp.MustCompile(`^[0-9]+$`)
	gpuUUIDRE           = regexp.MustCompile(`^GPU-[[:xdigit:]-]+$`)
)

// GPUJobMapping describes the jobs assigned to one whole GPU or GPU instance.
type GPUJobMapping struct {
	PhysicalGPUIdentifier string
	GPUInstanceID         string
	JobIDs                []string
}

// Mapping is the current set of scheduler-maintained GPU-to-job assignments.
type Mapping []GPUJobMapping

// Reader returns the current scheduler-maintained GPU-to-job mapping.
type Reader interface {
	Read() (Mapping, error)
	GPUIdentifierType() GPUIdentifierType
}

// FileReader reads the file convention used by dcgm-exporter and FleetInt's
// UUID extension. Each regular file is named for a GPU, optionally followed by
// a GPU instance ID, and contains one job ID per line. As in dcgm-exporter, a
// line containing only "0" marks an idle GPU and is not a job ID.
type FileReader struct {
	directory         string
	gpuIdentifierType GPUIdentifierType
}

// NewFileReader creates a reader for directory.
func NewFileReader(directory string, gpuIdentifierType GPUIdentifierType) *FileReader {
	return &FileReader{directory: directory, gpuIdentifierType: gpuIdentifierType}
}

// GPUIdentifierType returns the identifier used by mapping keys.
func (r *FileReader) GPUIdentifierType() GPUIdentifierType {
	return r.gpuIdentifierType
}

// Read reads a consistent-enough snapshot of the mapping directory. Mapping
// writers are expected to use locking and atomic replacement. A mapping file
// that cannot be read or exceeds a limit is skipped and logged, so one bad file
// does not hide the other GPUs.
func (r *FileReader) Read() (Mapping, error) {
	directory, err := os.Open(r.directory)
	if err != nil {
		if os.IsNotExist(err) {
			return Mapping{}, nil
		}
		return nil, fmt.Errorf("open job mapping directory: %w", err)
	}
	defer directory.Close()

	entries, err := directory.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read job mapping directory: %w", err)
	}

	mappings := make(Mapping, 0, len(entries))
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		physicalGPUIdentifier, gpuInstanceID, found := parseMappingFilename(
			entry.Name(),
			r.gpuIdentifierType,
		)
		if !found {
			continue
		}

		jobIDs, err := readJobIDs(directory, entry.Name())
		if err != nil {
			// A file removed between the directory listing and the open is a
			// normal Epilog race, not a problem to report.
			if !errors.Is(err, os.ErrNotExist) {
				log.Logger.Warnw(
					"skipped HPC job mapping file",
					"mappingFile", entry.Name(),
					"error", err,
				)
			}
			continue
		}
		if len(jobIDs) > 0 {
			mappings = append(mappings, GPUJobMapping{
				PhysicalGPUIdentifier: physicalGPUIdentifier,
				GPUInstanceID:         gpuInstanceID,
				JobIDs:                jobIDs,
			})
		}
	}
	return mappings, nil
}

// parseMappingFilename validates the filename syntax and separates its physical
// GPU identifier from the optional scheduler-provided GPU instance ID.
func parseMappingFilename(
	filename string,
	gpuIdentifierType GPUIdentifierType,
) (physicalGPUIdentifier string, gpuInstanceID string, found bool) {
	physicalGPUIdentifier, gpuInstanceID, hasGPUInstanceID := strings.Cut(filename, ".")
	if hasGPUInstanceID && !numericIdentifierRE.MatchString(gpuInstanceID) {
		return "", "", false
	}

	switch gpuIdentifierType {
	case GPUIdentifierDCGMIndex:
		found = numericIdentifierRE.MatchString(physicalGPUIdentifier)
	case GPUIdentifierUUID:
		found = gpuUUIDRE.MatchString(physicalGPUIdentifier)
	default:
		return "", "", false
	}
	if !found {
		return "", "", false
	}
	return physicalGPUIdentifier, gpuInstanceID, true
}

// readJobIDs returns the sorted, de-duplicated job IDs in one mapping file,
// opened relative to directory without following symlinks. Blank lines and the
// idle marker "0" are skipped; invalid lines are counted and logged. A file
// with more than maxJobIDsPerMapping unique job IDs is rejected as a whole.
func readJobIDs(directory *os.File, filename string) ([]string, error) {
	if directory == nil || filename == "" || filename == "." || filename == ".." || strings.ContainsRune(filename, os.PathSeparator) {
		return nil, fmt.Errorf("invalid mapping filename %q", filename)
	}

	fd, err := unix.Openat(
		int(directory.Fd()),
		filename,
		unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0,
	)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), filename)
	if f == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("open mapping file %q", filename)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("mapping file %q is not a regular file", filename)
	}
	if info.Size() > maxMappingFileSize {
		return nil, fmt.Errorf("mapping file exceeds %d bytes", maxMappingFileSize)
	}

	limited := io.LimitReader(f, maxMappingFileSize)
	scanner := bufio.NewScanner(limited)
	seen := make(map[string]struct{})
	invalidLineCount := 0
	for scanner.Scan() {
		jobID := strings.TrimSpace(scanner.Text())
		if jobID == "" || jobID == idleJobID {
			continue
		}
		if len(jobID) > maxJobIDLength || !utf8.ValidString(jobID) {
			invalidLineCount++
			continue
		}
		if _, found := seen[jobID]; found {
			continue
		}
		if len(seen) >= maxJobIDsPerMapping {
			return nil, fmt.Errorf("mapping file exceeds %d unique job IDs", maxJobIDsPerMapping)
		}
		seen[jobID] = struct{}{}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if invalidLineCount > 0 {
		log.Logger.Infow(
			"ignored invalid HPC job IDs in mapping file",
			"mappingFile", filename,
			"invalidLineCount", invalidLineCount,
		)
	}
	jobIDs := make([]string, 0, len(seen))
	for jobID := range seen {
		jobIDs = append(jobIDs, jobID)
	}
	sort.Strings(jobIDs)
	return jobIDs, nil
}
