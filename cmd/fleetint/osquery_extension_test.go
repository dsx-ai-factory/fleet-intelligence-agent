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

package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/config"
)

func defaultOsqueryExtensionConfig() *config.Config {
	return &config.Config{OsqueryExtension: &config.OsqueryExtensionConfig{
		SocketPath:    config.DefaultOsquerySocketPath,
		NvidiaSMIPath: config.DefaultOsqueryNvidiaSMIPath,
	}}
}

func TestConfigureOsqueryExtensionFromEnv(t *testing.T) {
	t.Setenv("FLEETINT_OSQUERY_EXTENSION_ENABLED", "true")
	t.Setenv("FLEETINT_OSQUERY_EXTENSION_SOCKET", "/var/lib/orbit/orbit-osquery.em")
	t.Setenv("FLEETINT_OSQUERY_EXTENSION_REFRESH_INTERVAL", "45m")
	t.Setenv("FLEETINT_OSQUERY_EXTENSION_NVIDIA_SMI", "")
	cfg := defaultOsqueryExtensionConfig()

	require.NoError(t, configureOsqueryExtensionFromEnv(cfg))
	require.True(t, cfg.OsqueryExtension.Enabled)
	require.Equal(t, "/var/lib/orbit/orbit-osquery.em", cfg.OsqueryExtension.SocketPath)
	require.Equal(t, 45*time.Minute, cfg.OsqueryExtension.RefreshInterval.Duration)
	require.Equal(t, "", cfg.OsqueryExtension.NvidiaSMIPath, "set but empty skips nvidia-smi")
}

func TestConfigureOsqueryExtensionFromEnvKeepsDefaults(t *testing.T) {
	cfg := defaultOsqueryExtensionConfig()
	require.NoError(t, configureOsqueryExtensionFromEnv(cfg))
	require.False(t, cfg.OsqueryExtension.Enabled)
	require.Equal(t, config.DefaultOsquerySocketPath, cfg.OsqueryExtension.SocketPath)
	require.Equal(t, config.DefaultOsqueryNvidiaSMIPath, cfg.OsqueryExtension.NvidiaSMIPath)
}

func TestConfigureOsqueryExtensionFromEnvRejectsBadValues(t *testing.T) {
	t.Setenv("FLEETINT_OSQUERY_EXTENSION_ENABLED", "maybe")
	require.Error(t, configureOsqueryExtensionFromEnv(defaultOsqueryExtensionConfig()))

	t.Setenv("FLEETINT_OSQUERY_EXTENSION_ENABLED", "true")
	t.Setenv("FLEETINT_OSQUERY_EXTENSION_REFRESH_INTERVAL", "10s")
	require.Error(t, configureOsqueryExtensionFromEnv(defaultOsqueryExtensionConfig()))
}

func TestConfigureOsqueryExtensionFromEnvWithoutConfig(t *testing.T) {
	t.Setenv("FLEETINT_OSQUERY_EXTENSION_ENABLED", "true")
	require.NoError(t, configureOsqueryExtensionFromEnv(&config.Config{}))
}
