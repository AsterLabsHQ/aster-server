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
	baselineName = "0001_baseline.sql"

	DemoTenantID  = "demo"
	DemoMemberID  = "producer"
	DemoProjectID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
)

//go:embed migrations/0001_baseline.sql
var baselineSQL string

//go:embed demo.sql
var demoSQL string

// MigrationHook runs domain initialization inside the migration transaction
// while holding the migration advisory lock and after schema scripts apply.
type MigrationHook func(ctx context.Context, tx *sql.Tx) error

func Migrate(ctx context.Context, db *sql.DB, hooks ...MigrationHook) error {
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
	digest := sha256.Sum256([]byte(baselineSQL))
	checksum := hex.EncodeToString(digest[:])
	var applied string
	err = tx.QueryRowContext(ctx, `SELECT checksum FROM schema_migrations WHERE name = $1`, baselineName).Scan(&applied)
	switch {
	case err == nil:
		if applied != checksum {
			return fmt.Errorf("migration %s changed after it was applied", baselineName)
		}
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, baselineSQL); err != nil {
			return fmt.Errorf("apply migration %s: %w", baselineName, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, checksum) VALUES ($1, $2)`, baselineName, checksum); err != nil {
			return err
		}
	default:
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
