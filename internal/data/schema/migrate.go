// Package schema owns initialization of the PostgreSQL schema.
package schema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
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

var baselineChecksum = fmt.Sprintf("%x", sha256.Sum256([]byte(baselineSQL)))

//go:embed service_grants.sql
var serviceGrantsSQL string

//go:embed runtime_status.sql
var runtimeStatusSQL string

//go:embed demo.sql
var demoSQL string

// SeedHook initializes domain data within the bootstrap or demo transaction.
type SeedHook func(ctx context.Context, tx *sql.Tx) error

// Migrate initializes the single baseline and can be rerun against that baseline.
func Migrate(ctx context.Context, db *sql.DB, hooks ...SeedHook) error {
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
	var entries int
	var applied sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT count(*), max(checksum) FILTER (WHERE name = $1) FROM schema_migrations`,
		baselineName).Scan(&entries, &applied); err != nil {
		return err
	}
	if entries == 0 {
		if _, err := tx.ExecContext(ctx, baselineSQL); err != nil {
			return fmt.Errorf("initialize schema baseline: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, checksum) VALUES ($1, $2)`, baselineName, baselineChecksum); err != nil {
			return err
		}
	} else if entries != 1 || applied.String != baselineChecksum {
		return RuntimeSchemaBehind
	}
	// Runtime grants follow the service binaries, independently of the
	// immutable data baseline. Refresh both views on retained databases too.
	if _, err := tx.ExecContext(ctx, serviceGrantsSQL); err != nil {
		return fmt.Errorf("install service grants: %w", err)
	}
	if _, err := tx.ExecContext(ctx, runtimeStatusSQL); err != nil {
		return fmt.Errorf("install runtime privilege checks: %w", err)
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
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id, role)
		SELECT tenant_id, id, 'owner' FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND user_id = $3
		AND disabled_at IS NULL ON CONFLICT DO NOTHING`,
		tenantID, memberID, userID)
	return err
}

func SeedDemo(ctx context.Context, db *sql.DB, hooks ...SeedHook) error {
	return seedDemo(ctx, db, false, hooks...)
}

// SeedDemoForSingleTenant permits the demo bootstrap only when it is the sole organization.
func SeedDemoForSingleTenant(ctx context.Context, db *sql.DB, hooks ...SeedHook) error {
	return seedDemo(ctx, db, true, hooks...)
}

func seedDemo(ctx context.Context, db *sql.DB, singleTenant bool, hooks ...SeedHook) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261212, 1)`); err != nil {
		return err
	}
	if singleTenant {
		var hasOtherTenant bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenants WHERE id <> $1)`, DemoTenantID).Scan(&hasOtherTenant); err != nil {
			return err
		}
		if hasOtherTenant {
			return fmt.Errorf("single address mode requires one organization")
		}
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
