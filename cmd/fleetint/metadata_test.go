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
	"bytes"
	"context"
	"flag"
	"os"
	"testing"

	pkgmetadata "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metadata"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/agentstate"
)

func TestWriteMetadataPreservesAgentIdentityAndMasksSecrets(t *testing.T) {
	metadata := map[string]string{
		"machine_id": "persisted-agent-uuid",
		"sak_token":  "secret-token-value",
		"hostname":   "node-01",
		"agent":      "custom-agent-label",
	}
	var out bytes.Buffer
	writeMetadata(&out, metadata)
	require.Equal(t, "agent: custom-agent-label\nagent_uuid: persisted-agent-uuid\nhostname: node-01\nmachine_id: persisted-agent-uuid\nsak_token: "+pkgmetadata.MaskToken("secret-token-value")+"\n", out.String())
	require.NotContains(t, metadata, "agent_uuid", "display alias must not migrate or duplicate persisted state")
}

func TestMetadataCommandInvalidatesChangedEnrollmentJWT(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("test expects non-root default state path resolution")
	}
	for _, tc := range []struct {
		key, value string
		invalidate bool
	}{
		{"backend_base_url", "https://other.example.com", true},
		{"sak_token", "new-sak", true},
		{"enrolled_at", "2026-01-01T00:00:00Z", true},
		{"sak_token", "sak", false},
	} {
		t.Run(tc.key+"/"+tc.value, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ctx := context.Background()
			state := agentstate.NewSQLite()
			require.NoError(t, state.SetBackendBaseURL(ctx, "https://backend.example.com"))
			require.NoError(t, state.SetSAK(ctx, "sak"))
			enrollment, err := state.GetEnrollment(ctx)
			require.NoError(t, err)
			require.NoError(t, state.SaveJWT(ctx, enrollment, "saved-jwt"))
			flags := flag.NewFlagSet("metadata", flag.ContinueOnError)
			flags.String("log-level", "error", "")
			flags.String("set-key", tc.key, "")
			flags.String("set-value", tc.value, "")
			require.NoError(t, metadataCommand(cli.NewContext(cli.NewApp(), flags, nil)))
			saved, err := state.GetEnrollment(ctx)
			require.NoError(t, err)
			if tc.invalidate {
				require.Empty(t, saved.JWT)
			} else {
				require.Equal(t, "saved-jwt", saved.JWT)
			}
		})
	}
}
