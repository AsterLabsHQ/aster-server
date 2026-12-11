// Package schema owns migration and bootstrap of the PostgreSQL schema.
package schema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

const (
	baselineName             = "0001_baseline.sql"
	eventStreamName          = "0002_event_stream.sql"
	jobsRuntimeName          = "0003_jobs_runtime.sql"
	attachmentMetadataName   = "0004_attachment_metadata.sql"
	attachmentBodyRetireName = "0005_attachment_filestore.sql"

	DemoTenantID  = "demo"
	DemoMemberID  = "producer"
	DemoProjectID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
)

//go:embed migrations/0001_baseline.sql
var baselineSQL string

//go:embed migrations/0002_event_stream.sql
var eventStreamSQL string

//go:embed migrations/0003_jobs_runtime.sql
var jobsRuntimeSQL string

//go:embed migrations/0004_attachment_metadata.sql
var attachmentMetadataSQL string

//go:embed migrations/0005_attachment_filestore.sql
var attachmentBodyRetireSQL string

//go:embed demo.sql
var demoSQL string

// MigrationHook runs domain initialization inside the migration transaction
// while holding the migration advisory lock and after schema scripts apply.
type MigrationHook func(ctx context.Context, tx *sql.Tx) error

func Migrate(ctx context.Context, db *sql.DB, hooks ...MigrationHook) error {
	return migrate(ctx, db, nil, hooks)
}

// MigrateWithAttachmentStore preserves existing attachment bodies in external
// storage before enabling the external-only PostgreSQL schema.
func MigrateWithAttachmentStore(ctx context.Context, db *sql.DB, importAttachment AttachmentImportFunc, hooks ...MigrationHook) error {
	return migrate(ctx, db, importAttachment, hooks)
}

func migrate(ctx context.Context, db *sql.DB, importAttachment AttachmentImportFunc, hooks []MigrationHook) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(49464612282)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return err
	}
	if err := applyMigration(ctx, tx, baselineName, baselineSQL, func() error {
		_, err := tx.ExecContext(ctx, baselineSQL)
		return err
	}); err != nil {
		return err
	}
	if err := applyMigration(ctx, tx, eventStreamName, eventStreamSQL, func() error {
		_, err := tx.ExecContext(ctx, eventStreamSQL)
		return err
	}); err != nil {
		return err
	}
	if err := applyMigration(ctx, tx, jobsRuntimeName, jobsRuntimeSQL, func() error {
		_, err := tx.ExecContext(ctx, jobsRuntimeSQL)
		return err
	}); err != nil {
		return err
	}
	if err := applyMigration(ctx, tx, attachmentMetadataName, attachmentMetadataSQL, func() error {
		_, err := tx.ExecContext(ctx, attachmentMetadataSQL)
		return err
	}); err != nil {
		return err
	}
	if err := applyMigration(ctx, tx, attachmentBodyRetireName, attachmentBodyRetireSQL, func() error {
		if err := evacuateAttachmentBodies(ctx, tx, importAttachment); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, attachmentBodyRetireSQL)
		return err
	}); err != nil {
		return err
	}
	for _, hook := range hooks {
		if hook == nil {
			continue
		}
		if err := hook(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func applyMigration(ctx context.Context, tx *sql.Tx, name, source string, execute func() error) error {
	digest := sha256.Sum256([]byte(source))
	checksum := hex.EncodeToString(digest[:])
	var applied string
	err := tx.QueryRowContext(ctx, `SELECT checksum FROM schema_migrations WHERE name = $1`, name).Scan(&applied)
	if err == nil {
		if applied != checksum {
			return fmt.Errorf("migration %s changed after it was applied", name)
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := execute(); err != nil {
		return fmt.Errorf("apply migration %s: %w", name, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, checksum) VALUES ($1, $2)`, name, checksum)
	return err
}

func ensureFixtureTenantAdmin(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id)
		SELECT tenant_id, id FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND user_id = $3
		AND disabled_at IS NULL ON CONFLICT DO NOTHING`,
		tenantID, memberID, userID)
	return err
}

func SeedDemo(ctx context.Context, db *sql.DB, hooks ...MigrationHook) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(49464612283)`); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenants WHERE id = $1)`, DemoTenantID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := tx.ExecContext(ctx, demoSQL); err != nil {
			return fmt.Errorf("seed demo: %w", err)
		}
		for _, hook := range hooks {
			if hook == nil {
				continue
			}
			if err := hook(ctx, tx); err != nil {
				return err
			}
		}
	}
	if err := ensureFixtureTenantAdmin(ctx, tx, DemoTenantID, DemoMemberID, uuid.MustParse("019b76da-a801-7a87-858d-5ed207400001")); err != nil {
		return err
	}
	return tx.Commit()
}
