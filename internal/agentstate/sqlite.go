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
	"fmt"
	"strings"
	"time"

	pkgmetadata "github.com/NVIDIA/fleet-intelligence-sdk/pkg/metadata"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/sqlite"
	"github.com/google/uuid"
	sqlite3 "github.com/mattn/go-sqlite3"

	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/config"
	"github.com/dsx-ai-factory/fleet-intelligence-agent/internal/endpoint"
)

type sqliteState struct {
	stateFileFn func() (string, error)
	dbRW, dbRO  *sql.DB
}

// NewSQLite returns a State backed by the agent sqlite metadata database.
func NewSQLite() State {
	return &sqliteState{stateFileFn: config.DefaultStateFile}
}

// NewSQLiteWithDB binds all persisted state to the server's configured database.
// The caller owns connection lifetime and file permissions; methods do not close it.
func NewSQLiteWithDB(dbRW, dbRO *sql.DB) State { return &sqliteState{dbRW: dbRW, dbRO: dbRO} }

func (s *sqliteState) close(db *sql.DB) {
	if s.stateFileFn != nil {
		_ = db.Close()
	}
}
func (s *sqliteState) securePermissions() error {
	if s.stateFileFn == nil {
		return nil
	}
	path, err := s.stateFileFn()
	if err != nil {
		return err
	}
	return config.SecureStateFilePermissions(path)
}

func (s *sqliteState) GetBackendBaseURL(ctx context.Context) (string, bool, error) {
	db, err := s.openReadOnly()
	if err != nil {
		return "", false, err
	}
	defer s.close(db)

	value, err := pkgmetadata.ReadMetadata(ctx, db, MetadataKeyBackendBaseURL)
	switch {
	case err == nil && value != "":
		baseURL, err := endpoint.DeriveBackendBaseURL(value)
		if err == nil {
			return baseURL, true, nil
		}
	case err == nil || isMetadataAbsentErr(err):
		// fall through to legacy endpoint keys
	default:
		return "", false, fmt.Errorf("read metadata %q: %w", MetadataKeyBackendBaseURL, err)
	}

	for _, key := range []string{"enroll_endpoint", "metrics_endpoint", "logs_endpoint", "nonce_endpoint"} {
		value, err := pkgmetadata.ReadMetadata(ctx, db, key)
		switch {
		case err == nil && value == "":
			continue
		case err == nil:
			baseURL, err := endpoint.DeriveBackendBaseURL(value)
			if err != nil {
				continue
			}
			return baseURL, true, nil
		case isMetadataAbsentErr(err):
			continue
		default:
			return "", false, fmt.Errorf("read metadata %q: %w", key, err)
		}
	}

	return "", false, nil
}

func (s *sqliteState) SetBackendBaseURL(ctx context.Context, value string) error {
	if _, err := endpoint.ValidateBackendEndpoint(value); err != nil {
		return fmt.Errorf("validate backend base URL: %w", err)
	}
	return s.setMetadata(ctx, MetadataKeyBackendBaseURL, value)
}

func (s *sqliteState) GetEnrollment(ctx context.Context) (Enrollment, error) {
	db, err := s.openReadOnly()
	if err != nil {
		return Enrollment{}, err
	}
	defer s.close(db)
	return ReadEnrollment(ctx, db)
}

// ReadEnrollment reads credentials in one SQLite snapshot, including metadata
// written by older agents that stored only endpoint-specific URLs.
func ReadEnrollment(ctx context.Context, db *sql.DB) (Enrollment, error) {
	return readEnrollment(ctx, db)
}

func readEnrollment(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (Enrollment, error) {
	values, err := readEnrollmentMetadata(ctx, db)
	if err != nil {
		return Enrollment{}, err
	}
	return enrollmentFromMetadata(values), nil
}

func readEnrollmentMetadata(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM gpud_metadata
 WHERE key IN ('backend_base_url', 'sak_token', 'enrolled_at', 'enrollment_revision', 'enroll_endpoint', 'metrics_endpoint', 'logs_endpoint', 'nonce_endpoint', 'token')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		values[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return values, nil
}

func enrollmentFromMetadata(values map[string]string) Enrollment {
	enrollment := Enrollment{SAK: values[MetadataKeySAKToken], Revision: values[MetadataKeyEnrolledAt], JWT: values[pkgmetadata.MetadataKeyToken]}
	if revision := values[MetadataKeyEnrollmentRevision]; revision != "" {
		enrollment.Revision = revision + ":" + enrollment.Revision
	}
	for _, key := range []string{MetadataKeyBackendBaseURL, "enroll_endpoint", "metrics_endpoint", "logs_endpoint", "nonce_endpoint"} {
		if raw := values[key]; raw != "" {
			if base, err := endpoint.DeriveBackendBaseURL(raw); err == nil {
				enrollment.BaseURL = base
				break
			}
		}
	}
	return enrollment
}

// SaveJWT cannot let a late response overwrite a newer enrollment's token.
func (s *sqliteState) SaveJWT(ctx context.Context, enrollment Enrollment, jwt string) error {
	db, err := s.openReadWrite()
	if err != nil {
		return err
	}
	defer s.close(db)
	if err := s.securePermissions(); err != nil {
		return fmt.Errorf("secure state file permissions: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := readEnrollment(ctx, tx)
	if err != nil {
		return err
	}
	current.JWT, enrollment.JWT = "", ""
	if current != enrollment {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO gpud_metadata (key, value) VALUES (?, ?)
 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, pkgmetadata.MetadataKeyToken, jwt); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *sqliteState) GetSAK(ctx context.Context) (string, bool, error) {
	return s.getMetadata(ctx, MetadataKeySAKToken)
}

// UpdateMetadata invalidates the saved JWT atomically when an enrollment input
// changes its effective identity. Unrelated and no-op updates preserve the JWT.
func UpdateMetadata(ctx context.Context, db *sql.DB, key, value string) error {
	switch key {
	case MetadataKeyEnrollmentRevision:
		return errors.New("enrollment revision is managed automatically")
	case MetadataKeyBackendBaseURL, MetadataKeySAKToken, MetadataKeyEnrolledAt,
		"enroll_endpoint", "metrics_endpoint", "logs_endpoint", "nonce_endpoint":
	default:
		return pkgmetadata.SetMetadata(ctx, db, key, value)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	values, err := readEnrollmentMetadata(ctx, tx)
	if err != nil {
		return err
	}
	if previous, exists := values[key]; exists && previous == value {
		return nil
	}
	before := enrollmentFromMetadata(values)
	values[key] = value
	after := enrollmentFromMetadata(values)
	if _, err := tx.ExecContext(ctx, `INSERT INTO gpud_metadata (key, value) VALUES (?, ?)
 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
		return err
	}
	if before != after {
		if _, err := tx.ExecContext(ctx, `DELETE FROM gpud_metadata WHERE key = ?`, pkgmetadata.MetadataKeyToken); err != nil {
			return err
		}
		// The editable enrollment timestamp must not be able to revive a snapshot.
		if _, err := tx.ExecContext(ctx, `INSERT INTO gpud_metadata (key, value) VALUES (?, ?)
 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, MetadataKeyEnrollmentRevision, uuid.NewString()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *sqliteState) SetSAK(ctx context.Context, value string) error {
	return s.setMetadata(ctx, MetadataKeySAKToken, value)
}

func (s *sqliteState) GetAgentUUID(ctx context.Context) (string, bool, error) {
	return s.getMetadata(ctx, pkgmetadata.MetadataKeyMachineID)
}

func (s *sqliteState) SetAgentUUID(ctx context.Context, value string) error {
	return s.setMetadata(ctx, pkgmetadata.MetadataKeyMachineID, value)
}

func (s *sqliteState) GetOrCreateAgentUUID(ctx context.Context, create func() (string, error)) (string, bool, error) {
	db, err := s.openReadWrite()
	if err != nil {
		return "", false, err
	}
	defer s.close(db)

	if err := s.securePermissions(); err != nil {
		return "", false, fmt.Errorf("secure state file permissions: %w", err)
	}
	if err := pkgmetadata.CreateTableMetadata(ctx, db); err != nil {
		return "", false, fmt.Errorf("create metadata table: %w", err)
	}

	return GetOrCreateAgentUUIDMetadata(ctx, db, create)
}

// GetOrCreateAgentUUIDMetadata atomically returns the committed agent UUID
// metadata value, creating it when missing or repairing an empty value.
func GetOrCreateAgentUUIDMetadata(ctx context.Context, db *sql.DB, create func() (string, error)) (string, bool, error) {
	if create == nil {
		return "", false, fmt.Errorf("agent UUID create function is required")
	}

	existing, ok, err := readAgentUUIDDB(ctx, db)
	if err != nil {
		return "", false, err
	} else if ok {
		return existing, false, nil
	}

	candidate, err := create()
	if err != nil {
		return "", false, err
	}
	if candidate == "" {
		return "", false, fmt.Errorf("created agent UUID is empty")
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO gpud_metadata (key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value
WHERE gpud_metadata.value = ''`,
		pkgmetadata.MetadataKeyMachineID,
		candidate,
	); err != nil {
		return "", false, fmt.Errorf("insert agent UUID metadata: %w", err)
	}

	committed, ok, err := readAgentUUIDDB(ctx, db)
	if err != nil {
		return "", false, err
	} else if !ok {
		return "", false, fmt.Errorf("agent UUID metadata was not committed")
	} else if committed == "" {
		return "", false, fmt.Errorf("agent UUID metadata is empty")
	}
	return committed, committed == candidate, nil
}

func readAgentUUIDDB(ctx context.Context, db *sql.DB) (string, bool, error) {
	var value string
	err := db.QueryRowContext(ctx, `
SELECT value FROM gpud_metadata WHERE key = ?`,
		pkgmetadata.MetadataKeyMachineID,
	).Scan(&value)
	switch {
	case err == nil && value != "":
		return value, true, nil
	case err == nil:
		return "", false, nil
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	default:
		return "", false, fmt.Errorf("read agent UUID metadata: %w", err)
	}
}

func (s *sqliteState) GetNodeGroup(ctx context.Context) (string, bool, error) {
	return s.getMetadata(ctx, MetadataKeyNodeGroup)
}

func (s *sqliteState) SetNodeGroup(ctx context.Context, value string) error {
	return s.setMetadata(ctx, MetadataKeyNodeGroup, value)
}

func (s *sqliteState) GetComputeZone(ctx context.Context) (string, bool, error) {
	return s.getMetadata(ctx, MetadataKeyComputeZone)
}

func (s *sqliteState) SetComputeZone(ctx context.Context, value string) error {
	return s.setMetadata(ctx, MetadataKeyComputeZone, value)
}

func (s *sqliteState) GetNodePlacement(ctx context.Context) (string, bool, string, bool, error) {
	db, err := s.openReadOnly()
	if err != nil {
		return "", false, "", false, err
	}
	defer s.close(db)

	return ReadNodePlacementMetadata(ctx, db)
}

// ReadNodePlacementMetadata reads node group and compute zone in one SQLite
// statement so callers observe both values from the same database snapshot.
func ReadNodePlacementMetadata(ctx context.Context, db *sql.DB) (string, bool, string, bool, error) {
	if db == nil {
		return "", false, "", false, fmt.Errorf("read node placement metadata: database is required")
	}

	var nodeGroup, computeZone string
	err := db.QueryRowContext(ctx, `
SELECT
  COALESCE(MAX(CASE WHEN key = ? THEN value END), ''),
  COALESCE(MAX(CASE WHEN key = ? THEN value END), '')
FROM gpud_metadata
WHERE key IN (?, ?)`,
		MetadataKeyNodeGroup,
		MetadataKeyComputeZone,
		MetadataKeyNodeGroup,
		MetadataKeyComputeZone,
	).Scan(&nodeGroup, &computeZone)
	if err != nil {
		if isMetadataAbsentErr(err) {
			return "", false, "", false, nil
		}
		return "", false, "", false, fmt.Errorf("read node placement metadata: %w", err)
	}
	return nodeGroup, nodeGroup != "", computeZone, computeZone != "", nil
}

func (s *sqliteState) SetNodePlacement(ctx context.Context, nodeGroup, computeZone string) error {
	db, err := s.openReadWrite()
	if err != nil {
		return err
	}
	defer s.close(db)

	if err := s.securePermissions(); err != nil {
		return fmt.Errorf("secure state file permissions: %w", err)
	}
	if err := pkgmetadata.CreateTableMetadata(ctx, db); err != nil {
		return fmt.Errorf("create metadata table: %w", err)
	}
	return UpdateNodePlacementMetadata(ctx, db, &nodeGroup, &computeZone)
}

// UpdateNodePlacementMetadata atomically updates the supplied placement
// fields and preserves either existing value whose argument is nil.
func UpdateNodePlacementMetadata(ctx context.Context, db *sql.DB, nodeGroup, computeZone *string) error {
	if db == nil {
		return fmt.Errorf("update node placement metadata: database is required")
	}
	if nodeGroup == nil && computeZone == nil {
		return nil
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO gpud_metadata (key, value) VALUES
  (?, COALESCE(?, (SELECT value FROM gpud_metadata WHERE key = ?), '')),
  (?, COALESCE(?, (SELECT value FROM gpud_metadata WHERE key = ?), ''))
ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		MetadataKeyNodeGroup,
		optionalStringValue(nodeGroup),
		MetadataKeyNodeGroup,
		MetadataKeyComputeZone,
		optionalStringValue(computeZone),
		MetadataKeyComputeZone,
	); err != nil {
		return fmt.Errorf("update node placement metadata: %w", err)
	}
	return nil
}

func optionalStringValue(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func (s *sqliteState) GetEnrollmentTime(ctx context.Context) (time.Time, bool, error) {
	value, ok, err := s.getMetadata(ctx, MetadataKeyEnrolledAt)
	if err != nil || !ok {
		return time.Time{}, ok, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("parse metadata %q: %w", MetadataKeyEnrolledAt, err)
	}
	return parsed.UTC(), true, nil
}

func (s *sqliteState) SetEnrollmentTime(ctx context.Context, value time.Time) error {
	if value.IsZero() {
		return fmt.Errorf("enrollment time cannot be zero")
	}
	return s.setMetadata(ctx, MetadataKeyEnrolledAt, value.UTC().Format(time.RFC3339Nano))
}

func (s *sqliteState) getMetadata(ctx context.Context, key string) (string, bool, error) {
	db, err := s.openReadOnly()
	if err != nil {
		return "", false, err
	}
	defer s.close(db)

	value, err := pkgmetadata.ReadMetadata(ctx, db, key)
	if err != nil {
		if isMetadataAbsentErr(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read metadata %q: %w", key, err)
	}
	if value == "" {
		return "", false, nil
	}
	return value, true, nil
}

func (s *sqliteState) setMetadata(ctx context.Context, key, value string) error {
	db, err := s.openReadWrite()
	if err != nil {
		return err
	}
	defer s.close(db)

	if err := s.securePermissions(); err != nil {
		return fmt.Errorf("secure state file permissions: %w", err)
	}
	if err := pkgmetadata.CreateTableMetadata(ctx, db); err != nil {
		return fmt.Errorf("create metadata table: %w", err)
	}
	if err := UpdateMetadata(ctx, db, key, value); err != nil {
		return fmt.Errorf("set metadata %q: %w", key, err)
	}
	return nil
}

func (s *sqliteState) openReadOnly() (*sql.DB, error) {
	if s.stateFileFn == nil {
		if s.dbRO == nil {
			return nil, errors.New("state read-only database is required")
		}
		return s.dbRO, nil
	}
	stateFile, err := s.stateFileFn()
	if err != nil {
		return nil, fmt.Errorf("get state file path: %w", err)
	}
	db, err := sqlite.Open(stateFile, sqlite.WithReadOnly(true))
	if err != nil {
		return nil, fmt.Errorf("open state database read-only: %w", err)
	}
	return db, nil
}

func isMetadataAbsentErr(err error) bool {
	if errors.Is(err, sql.ErrNoRows) {
		return true
	}

	var sqliteErr sqlite3.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrError && strings.Contains(strings.ToLower(sqliteErr.Error()), "no such table")
}

func (s *sqliteState) openReadWrite() (*sql.DB, error) {
	if s.stateFileFn == nil {
		if s.dbRW == nil {
			return nil, errors.New("state read-write database is required")
		}
		return s.dbRW, nil
	}
	stateFile, err := s.stateFileFn()
	if err != nil {
		return nil, fmt.Errorf("get state file path: %w", err)
	}
	db, err := sqlite.Open(stateFile)
	if err != nil {
		return nil, fmt.Errorf("open state database: %w", err)
	}
	return db, nil
}
