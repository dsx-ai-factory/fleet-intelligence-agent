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

package agentstate

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	pkgmetadata "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metadata"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/sqlite"
	"github.com/stretchr/testify/require"
)

func newTestSQLiteState(t *testing.T) *sqliteState {
	t.Helper()
	stateFile := filepath.Join(t.TempDir(), "agent.state")
	return &sqliteState{
		stateFileFn: func() (string, error) {
			return stateFile, nil
		},
	}
}

func TestSQLiteStateRoundTrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)

	err := state.SetBackendBaseURL(ctx, "https://backend.example.com")
	require.NoError(t, err)
	err = state.SetSAK(ctx, "sak-token")
	require.NoError(t, err)
	err = state.SetAgentUUID(ctx, "node-1")
	require.NoError(t, err)
	err = state.SetNodeGroup(ctx, "group-a")
	require.NoError(t, err)
	err = state.SetComputeZone(ctx, "us-west-2a")
	require.NoError(t, err)
	enrollmentTime := time.Date(2026, 5, 6, 15, 0, 0, 123456789, time.UTC)
	err = state.SetEnrollmentTime(ctx, enrollmentTime)
	require.NoError(t, err)

	value, ok, err := state.GetBackendBaseURL(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "https://backend.example.com", value)

	value, ok, err = state.GetSAK(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "sak-token", value)

	value, ok, err = state.GetAgentUUID(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "node-1", value)

	value, ok, err = state.GetNodeGroup(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "group-a", value)

	stateFile, err := state.stateFileFn()
	require.NoError(t, err)
	db, err := sqlite.Open(stateFile, sqlite.WithReadOnly(true))
	require.NoError(t, err)
	defer db.Close()
	value, err = pkgmetadata.ReadMetadata(ctx, db, "node_group")
	require.NoError(t, err)
	require.Equal(t, "group-a", value)

	value, ok, err = state.GetComputeZone(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "us-west-2a", value)

	gotEnrollmentTime, ok, err := state.GetEnrollmentTime(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, enrollmentTime, gotEnrollmentTime)
}

func TestSQLiteStateMissingValue(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)

	err := state.SetSAK(ctx, "sak-token")
	require.NoError(t, err)

	value, ok, err := state.GetBackendBaseURL(ctx)
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, value)
}

func TestSQLiteStateNodePlacementRoundTrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)

	err := state.SetNodePlacement(ctx, "group-a", "zone-a")
	require.NoError(t, err)

	nodeGroup, nodeGroupOK, computeZone, computeZoneOK, err := state.GetNodePlacement(ctx)
	require.NoError(t, err)
	require.True(t, nodeGroupOK)
	require.Equal(t, "group-a", nodeGroup)
	require.True(t, computeZoneOK)
	require.Equal(t, "zone-a", computeZone)

	err = state.SetNodePlacement(ctx, "", "zone-b")
	require.NoError(t, err)
	nodeGroup, nodeGroupOK, computeZone, computeZoneOK, err = state.GetNodePlacement(ctx)
	require.NoError(t, err)
	require.False(t, nodeGroupOK)
	require.Empty(t, nodeGroup)
	require.True(t, computeZoneOK)
	require.Equal(t, "zone-b", computeZone)
}

func TestSQLiteStateNodePlacementUpdateRollsBackBothValues(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)
	require.NoError(t, state.SetNodePlacement(ctx, "group-a", "zone-a"))

	stateFile, err := state.stateFileFn()
	require.NoError(t, err)
	db, err := sqlite.Open(stateFile)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
CREATE TRIGGER reject_compute_zone_update
BEFORE UPDATE ON gpud_metadata
WHEN NEW.key = 'compute_zone' AND NEW.value = 'rejected-zone'
BEGIN
  SELECT RAISE(ABORT, 'reject compute zone update');
END`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	err = state.SetNodePlacement(ctx, "group-b", "rejected-zone")
	require.ErrorContains(t, err, "reject compute zone update")

	nodeGroup, nodeGroupOK, computeZone, computeZoneOK, err := state.GetNodePlacement(ctx)
	require.NoError(t, err)
	require.True(t, nodeGroupOK)
	require.Equal(t, "group-a", nodeGroup)
	require.True(t, computeZoneOK)
	require.Equal(t, "zone-a", computeZone)
}

func TestSQLiteStateGetOrCreateAgentUUID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)

	value, created, err := state.GetOrCreateAgentUUID(ctx, func() (string, error) {
		return "node-created", nil
	})
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, "node-created", value)

	value, created, err = state.GetOrCreateAgentUUID(ctx, func() (string, error) {
		t.Fatal("create should not run when agent UUID is already persisted")
		return "", nil
	})
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, "node-created", value)

	emptyRowState := newTestSQLiteState(t)
	err = emptyRowState.SetAgentUUID(ctx, "")
	require.NoError(t, err)

	value, created, err = emptyRowState.GetOrCreateAgentUUID(ctx, func() (string, error) {
		return "node-repaired", nil
	})
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, "node-repaired", value)

	value, ok, err := emptyRowState.GetAgentUUID(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "node-repaired", value)
}

func TestSQLiteStateMissingMetadataTableIsTreatedAsAbsent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)

	stateFile, err := state.stateFileFn()
	require.NoError(t, err)

	db, err := sqlite.Open(stateFile)
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA user_version = 1")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	for _, get := range []func(context.Context) (string, bool, error){
		state.GetSAK,
		state.GetAgentUUID,
		state.GetNodeGroup,
		state.GetComputeZone,
	} {
		value, ok, err := get(ctx)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, value)
	}

	enrollmentTime, ok, err := state.GetEnrollmentTime(ctx)
	require.NoError(t, err)
	require.False(t, ok)
	require.True(t, enrollmentTime.IsZero())
}

func TestSQLiteStateSetBackendBaseURLValidatesInput(t *testing.T) {
	t.Parallel()

	state := newTestSQLiteState(t)

	err := state.SetBackendBaseURL(context.Background(), "http://example.com")
	require.Error(t, err)

	err = state.SetBackendBaseURL(context.Background(), "not-a-url")
	require.Error(t, err)

	err = state.SetEnrollmentTime(context.Background(), time.Time{})
	require.Error(t, err)
}

func TestSQLiteStateGetBackendBaseURLFallsBackToLegacyEndpoints(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)

	err := state.setMetadata(ctx, "metrics_endpoint", "https://backend.example.com/api/v1/health/metrics")
	require.NoError(t, err)

	value, ok, err := state.GetBackendBaseURL(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "https://backend.example.com", value)
}

func TestSQLiteStateGetBackendBaseURLSkipsMalformedValues(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)

	err := state.setMetadata(ctx, MetadataKeyBackendBaseURL, "not-a-url")
	require.NoError(t, err)
	err = state.setMetadata(ctx, "enroll_endpoint", "also-not-a-url")
	require.NoError(t, err)
	err = state.setMetadata(ctx, "metrics_endpoint", "https://backend.example.com/api/v1/health/metrics")
	require.NoError(t, err)

	value, ok, err := state.GetBackendBaseURL(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "https://backend.example.com", value)
}

func TestSQLiteStateStateFileErrors(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	state := &sqliteState{
		stateFileFn: func() (string, error) {
			return "", boom
		},
	}

	_, _, err := state.GetSAK(context.Background())
	require.ErrorIs(t, err, boom)

	err = state.SetSAK(context.Background(), "sak-token")
	require.ErrorIs(t, err, boom)
}

func TestNewSQLite(t *testing.T) {
	t.Parallel()
	require.NotNil(t, NewSQLite())
}

func TestSQLiteStateGetBackendBaseURLPropagatesReadErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	state := newTestSQLiteState(t)

	stateFile, err := state.stateFileFn()
	require.NoError(t, err)

	db, err := sqlite.Open(stateFile)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	_, _, err = state.GetBackendBaseURL(ctx)
	require.Error(t, err)
	require.NotErrorIs(t, err, sql.ErrNoRows)
}

// An upgrade must keep the identity stored by earlier agent releases. Seed the
// legacy key directly so this cannot pass by changing both accessor implementations.
func TestSQLiteStateAgentUUIDUsesPersistedLegacyKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	state := newTestSQLiteState(t)
	stateFile, err := state.stateFileFn()
	require.NoError(t, err)
	db, err := sqlite.Open(stateFile)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, pkgmetadata.CreateTableMetadata(ctx, db))
	_, err = db.ExecContext(ctx, `INSERT INTO gpud_metadata (key, value) VALUES ('machine_id', 'persisted-agent-uuid')`)
	require.NoError(t, err)
	value, ok, err := state.GetAgentUUID(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "persisted-agent-uuid", value)
	value, created, err := state.GetOrCreateAgentUUID(ctx, func() (string, error) {
		t.Fatal("an upgrade must not replace the persisted agent UUID")
		return "", nil
	})
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, "persisted-agent-uuid", value)
	require.NoError(t, state.SetAgentUUID(ctx, "updated-agent-uuid"))
	var stored string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT value FROM gpud_metadata WHERE key = 'machine_id'`).Scan(&stored))
	require.Equal(t, "updated-agent-uuid", stored)
	var aliases int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM gpud_metadata WHERE key = 'agent_uuid'`).Scan(&aliases))
	require.Zero(t, aliases, "renaming accessors must not introduce a second persisted identity")
}

func TestEnrollmentSnapshotPreservesLegacyJWTAndIdentity(t *testing.T) {
	ctx := context.Background()
	state := newTestSQLiteState(t)
	file, err := state.stateFileFn()
	require.NoError(t, err)
	db, err := sqlite.Open(file)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, pkgmetadata.CreateTableMetadata(ctx, db))
	// Seed old-format state directly, without a managed revision identifier.
	for key, value := range map[string]string{
		MetadataKeySAKToken: "sak", pkgmetadata.MetadataKeyMachineID: "node",
		MetadataKeyNodeGroup: "group", MetadataKeyComputeZone: "zone",
		MetadataKeyEnrolledAt:        time.Unix(100, 0).UTC().Format(time.RFC3339Nano),
		"metrics_endpoint":           "https://backend.example.com/api/v1/health/metrics",
		pkgmetadata.MetadataKeyToken: "old-jwt",
	} {
		require.NoError(t, pkgmetadata.SetMetadata(ctx, db, key, value))
	}
	enrollment, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.Equal(t, Enrollment{BaseURL: "https://backend.example.com", SAK: "sak", Revision: time.Unix(100, 0).UTC().Format(time.RFC3339Nano), JWT: "old-jwt"}, enrollment)
	node, ok, err := state.GetAgentUUID(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "node", node)
	group, _, zone, _, err := state.GetNodePlacement(ctx)
	require.NoError(t, err)
	require.Equal(t, "group", group)
	require.Equal(t, "zone", zone)
}

func TestMetadataUpdatesInvalidateOnlyChangedEnrollmentJWT(t *testing.T) {
	for _, tc := range []struct {
		name, endpointKey, updateKey, value string
		invalidate                          bool
	}{
		{"backend", MetadataKeyBackendBaseURL, MetadataKeyBackendBaseURL, "https://other.example.com", true},
		{"SAK", MetadataKeyBackendBaseURL, MetadataKeySAKToken, "new-sak", true},
		{"revision", MetadataKeyBackendBaseURL, MetadataKeyEnrolledAt, "new-revision", true},
		{"legacy enroll", "enroll_endpoint", "enroll_endpoint", "https://other.example.com/enroll", true},
		{"legacy metrics", "metrics_endpoint", "metrics_endpoint", "https://other.example.com/metrics", true},
		{"legacy logs", "logs_endpoint", "logs_endpoint", "https://other.example.com/logs", true},
		{"legacy nonce", "nonce_endpoint", "nonce_endpoint", "https://other.example.com/nonce", true},
		{"unchanged SAK", MetadataKeyBackendBaseURL, MetadataKeySAKToken, "sak", false},
		{"equivalent endpoint", MetadataKeyBackendBaseURL, MetadataKeyBackendBaseURL, "https://backend.example.com/", false},
		{"unrelated metadata", MetadataKeyBackendBaseURL, MetadataKeyNodeGroup, "group", false},
		{"inactive legacy endpoint", MetadataKeyBackendBaseURL, "metrics_endpoint", "https://other.example.com/metrics", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			state := newTestSQLiteState(t)
			path, err := state.stateFileFn()
			require.NoError(t, err)
			db, err := sqlite.Open(path)
			require.NoError(t, err)
			defer db.Close()
			require.NoError(t, pkgmetadata.CreateTableMetadata(ctx, db))
			for key, value := range map[string]string{tc.endpointKey: "https://backend.example.com", MetadataKeySAKToken: "sak", MetadataKeyEnrolledAt: "original-revision", pkgmetadata.MetadataKeyToken: "original-jwt"} {
				require.NoError(t, pkgmetadata.SetMetadata(ctx, db, key, value))
			}
			before, err := state.GetEnrollment(ctx)
			require.NoError(t, err)
			require.NoError(t, UpdateMetadata(ctx, db, tc.updateKey, tc.value))
			after, err := state.GetEnrollment(ctx)
			require.NoError(t, err)
			if tc.invalidate {
				require.Empty(t, after.JWT)
				require.NotEqual(t, before.Revision, after.Revision)
				// An already-running old session cannot put its token back.
				require.NoError(t, state.SaveJWT(ctx, before, "late-jwt"))
				after, err = state.GetEnrollment(ctx)
				require.NoError(t, err)
				require.Empty(t, after.JWT)
			} else {
				require.Equal(t, before, after)
			}
		})
	}
}

func TestMetadataEnrollmentUpdateRollsBackWhenInvalidationFails(t *testing.T) {
	ctx := context.Background()
	state := newTestSQLiteState(t)
	require.NoError(t, state.SetBackendBaseURL(ctx, "https://backend.example.com"))
	require.NoError(t, state.SetSAK(ctx, "sak"))
	before, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.NoError(t, state.SaveJWT(ctx, before, "saved-jwt"))
	before, err = state.GetEnrollment(ctx)
	require.NoError(t, err)
	path, err := state.stateFileFn()
	require.NoError(t, err)
	db, err := sqlite.Open(path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.ExecContext(ctx, `CREATE TRIGGER reject_token_delete BEFORE DELETE ON gpud_metadata
 WHEN OLD.key = 'token' BEGIN SELECT RAISE(ABORT, 'cannot delete token'); END`)
	require.NoError(t, err)
	require.Error(t, UpdateMetadata(ctx, db, MetadataKeySAKToken, "new-sak"))
	after, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestMetadataNoOpDoesNotWrite(t *testing.T) {
	ctx := context.Background()
	state := newTestSQLiteState(t)
	require.NoError(t, state.SetSAK(ctx, "sak"))
	path, err := state.stateFileFn()
	require.NoError(t, err)
	db, err := sqlite.Open(path)
	require.NoError(t, err)
	defer db.Close()
	var before, after int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before))
	require.NoError(t, UpdateMetadata(ctx, db, MetadataKeySAKToken, "sak"))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after))
	require.Equal(t, before, after, "writing an identical enrollment value should not modify the database")
}

func TestEnrollmentTimestampRevertRejectsLateJWT(t *testing.T) {
	ctx := context.Background()
	state := newTestSQLiteState(t)
	require.NoError(t, state.SetBackendBaseURL(ctx, "https://backend.example.com"))
	require.NoError(t, state.SetSAK(ctx, "sak"))
	originalTime := time.Unix(100, 0).UTC()
	require.NoError(t, state.SetEnrollmentTime(ctx, originalTime))
	original, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.NoError(t, state.SaveJWT(ctx, original, "original-jwt"))
	path, err := state.stateFileFn()
	require.NoError(t, err)
	db, err := sqlite.Open(path)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, UpdateMetadata(ctx, db, MetadataKeyEnrolledAt, time.Unix(200, 0).UTC().Format(time.RFC3339Nano)))
	changed, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.Empty(t, changed.JWT)
	require.NoError(t, state.SaveJWT(ctx, changed, "changed-jwt"))
	require.NoError(t, UpdateMetadata(ctx, db, MetadataKeyEnrolledAt, originalTime.Format(time.RFC3339Nano)))
	reverted, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.Empty(t, reverted.JWT)
	require.NoError(t, state.SaveJWT(ctx, original, "late-original-jwt"))
	require.NoError(t, state.SaveJWT(ctx, changed, "late-changed-jwt"))
	saved, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.Empty(t, saved.JWT, "reverting enrolled_at must not let an old snapshot restore its JWT")
	require.NotEqual(t, original.Revision, saved.Revision)
	require.NotEqual(t, changed.Revision, saved.Revision)
	storedTime, ok, err := state.GetEnrollmentTime(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, originalTime, storedTime, "the editable timestamp must retain the operator's value")
}

func TestEnrollmentRevisionCannotBeEdited(t *testing.T) {
	ctx := context.Background()
	state := newTestSQLiteState(t)
	require.NoError(t, state.SetSAK(ctx, "sak"))
	before, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	path, err := state.stateFileFn()
	require.NoError(t, err)
	db, err := sqlite.Open(path)
	require.NoError(t, err)
	defer db.Close()
	require.Error(t, UpdateMetadata(ctx, db, MetadataKeyEnrollmentRevision, "previous-revision"))
	after, err := state.GetEnrollment(ctx)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
