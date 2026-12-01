// Copyright 2024 Lepton AI Inc
// Source: https://github.com/leptonai/gpud

package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"

	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/file"
	"github.com/google/uuid"
)

// GetDmidecodeUUID reads the SMBIOS/DMI system UUID.
//
// It asks dmidecode for the single "system-uuid" string instead of dumping the
// whole "-t system" block. That block also carries the system serial number
// and product name, and dmidecode output can end up in an error message, so
// requesting it would pull identifiers this package never reads.
func GetDmidecodeUUID(ctx context.Context) (string, error) {
	dmidecodePath, err := file.LocateExecutable("dmidecode")
	if err != nil {
		return "", errors.New("dmidecode not found")
	}

	cmd := exec.CommandContext(ctx, dmidecodePath, "-s", "system-uuid")
	cmd.Stderr = io.Discard
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to read dmidecode system uuid: %w", err)
	}

	// Some dmidecode versions prepend SMBIOS warnings as comment lines.
	var value string
	for line := range strings.SplitSeq(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			value = line
		}
	}
	if err := validateDmidecodeUUID(value); err != nil {
		return "", err
	}

	return value, nil
}

func validateDmidecodeUUID(id string) error {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return errors.New("dmidecode UUID not found")
	}
	if _, err := uuid.Parse(trimmed); err != nil || len(trimmed) != 36 {
		return errors.New("invalid UUID from dmidecode")
	}
	return nil
}

// machineIDPaths are the systemd and legacy D-Bus locations of the same OS
// machine ID.
// ref. https://github.com/google/cadvisor/blob/854445c010e0b634fcd855a20681ae986da235df/machine/info.go#L39
var machineIDPaths = []string{
	"/etc/machine-id",
	"/var/lib/dbus/machine-id",
}

// GetOSMachineID returns the OS machine ID as reported, from /etc/machine-id or
// its legacy D-Bus location /var/lib/dbus/machine-id. It returns an empty
// string when neither exists and never substitutes another identifier.
func GetOSMachineID() (string, error) {
	return getOSMachineID(machineIDPaths)
}

func getOSMachineID(files []string) (string, error) {
	for _, path := range files {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(content)), nil
	}
	return "", nil
}

// GetOSName reads the os name from the /etc/os-release file.
func GetOSName() (string, error) {
	return getOSName("/etc/os-release")
}

func getOSName(file string) (string, error) {
	if _, err := os.Stat(file); err != nil {
		return "", err
	}

	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = f.Close()
	}()

	name := ""
	prettyName := ""
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "NAME=") {
			name = strings.TrimSpace(strings.TrimPrefix(line, "NAME="))
			name = strings.TrimSpace(strings.Trim(name, "\""))
		}
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			prettyName = strings.TrimSpace(strings.TrimPrefix(line, "PRETTY_NAME="))
			prettyName = strings.TrimSpace(strings.Trim(prettyName, "\""))
		}
	}
	if prettyName != "" {
		return prettyName, nil
	}
	return name, nil
}

const dmiDir = "/sys/class/dmi"

// GetSystemUUID returns the DMI product UUID of the machine as reported.
// It returns an empty string and an error when the UUID is missing or is not a
// standard 36-character UUID. It never falls back to another identifier such as
// /etc/machine-id, because the backend uses this value as hardware identity
// evidence. Placeholder values are reported unchanged; consumers that need a
// usable identity must reject them.
func GetSystemUUID() (string, error) {
	return getSystemUUID(path.Join(dmiDir, "id", "product_uuid"))
}

func getSystemUUID(productUUIDPath string) (string, error) {
	content, err := os.ReadFile(productUUIDPath)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(content))
	if _, err := uuid.Parse(id); err != nil || len(id) != 36 {
		return "", fmt.Errorf("invalid DMI product UUID %q", id)
	}
	return id, nil
}
