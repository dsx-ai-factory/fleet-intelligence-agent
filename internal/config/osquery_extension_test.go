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

package config

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDefaultOsqueryExtension(t *testing.T) {
	cfg, err := Default(context.Background())
	require.NoError(t, err)
	require.NotNil(t, cfg.OsqueryExtension)
	assert.False(t, cfg.OsqueryExtension.Enabled, "off unless asked for")
	assert.Equal(t, "/opt/orbit/orbit-osquery.em", cfg.OsqueryExtension.SocketPath)
	assert.Equal(t, metav1.Duration{Duration: 30 * time.Minute}, cfg.OsqueryExtension.RefreshInterval)
	assert.Equal(t, "nvidia-smi", cfg.OsqueryExtension.NvidiaSMIPath)
}

func TestValidateOsqueryExtension(t *testing.T) {
	valid := func() *OsqueryExtensionConfig {
		return &OsqueryExtensionConfig{
			Enabled:         true,
			SocketPath:      DefaultOsquerySocketPath,
			RefreshInterval: metav1.Duration{Duration: DefaultOsqueryExtensionRefreshInterval},
		}
	}

	assert.NoError(t, validateOsqueryExtensionConfig(nil))
	assert.NoError(t, validateOsqueryExtensionConfig(valid()))

	disabled := valid()
	disabled.Enabled = false
	disabled.SocketPath = "relative.em"
	assert.NoError(t, validateOsqueryExtensionConfig(disabled), "a disabled extension isn't validated")

	relative := valid()
	relative.SocketPath = "orbit-osquery.em"
	assert.ErrorContains(t, validateOsqueryExtensionConfig(relative), "absolute path")

	long := valid()
	long.SocketPath = "/" + strings.Repeat("a", MaxOsquerySocketPathLength)
	assert.ErrorContains(t, validateOsqueryExtensionConfig(long), "at most 97 characters")

	fast := valid()
	fast.RefreshInterval = metav1.Duration{Duration: 30 * time.Second}
	assert.ErrorContains(t, validateOsqueryExtensionConfig(fast), "refresh_interval")
}
