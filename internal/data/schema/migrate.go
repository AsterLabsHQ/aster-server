// Package schema owns initialization of the PostgreSQL schema.
package schema

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

const (
	DemoTenantID  = "demo"
	DemoMemberID  = "producer"
	DemoProjectID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
)

//go:embed migrations/*.sql
var files embed.FS

var sharedPlan, planError = migrate.Embedded(files)

//go:embed service_grants.sql
var serviceGrantsSQL string

//go:embed runtime_status.sql
var runtimeStatusSQL string

//go:embed demo.sql
var demoSQL string

// SeedHook initializes domain data within the bootstrap or demo transaction.
type SeedHook func(ctx context.Context, tx *sql.Tx) error

// Migrate installs the baseline or refreshes a matching installation.
func Migrate(ctx context.Context, db *sql.DB, hooks ...SeedHook) error {
	if planError != nil {
		return planError
	}
	plan := sharedPlan
	plan.Refresh = func(ctx context.Context, tx *sql.Tx) error {
		if err := installViews(ctx, tx); err != nil {
			return err
		}
		for _, hook := range hooks {
			if hook != nil {
				if err := hook(ctx, tx); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := plan.Apply(ctx, db)
	if errors.Is(err, migrate.ErrRebuild) {
		return RuntimeSchemaMismatch
	}
	return err
}

func installViews(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, serviceGrantsSQL); err != nil {
		return fmt.Errorf("install service grants: %w", err)
	}
	if _, err := tx.ExecContext(ctx, runtimeStatusSQL); err != nil {
		return fmt.Errorf("install runtime privilege checks: %w", err)
	}
	var invalid string
	err := tx.QueryRowContext(ctx, `SELECT object_name FROM runtime_grant_projection WHERE lock_valid IS NOT TRUE LIMIT 1`).Scan(&invalid)
	if err == nil {
		return fmt.Errorf("unsafe or missing runtime lock column: %s", invalid)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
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
