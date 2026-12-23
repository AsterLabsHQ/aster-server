// Package schema owns initialization of the PostgreSQL schema.
package schema

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

const (
	baselineName = "0001_baseline.sql"

	DemoTenantID  = "demo"
	DemoMemberID  = "producer"
	DemoProjectID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
)

//go:embed migrations/*.sql
var files embed.FS

var sharedPlan, planError = migrate.Embedded(files)
var knownMigrations = migrationHistory()
var baselineChecksum = func() string {
	if len(knownMigrations) == 0 {
		return ""
	}
	return knownMigrations[0].Checksum
}()

func migrationHistory() []migration {
	var result []migration
	for _, e := range sharedPlan.History() {
		result = append(result, migration{e.Version, e.Name, e.Checksum})
	}
	return result
}

//go:embed desired.sql
var desiredSQL string

//go:embed service_grants.sql
var serviceGrantsSQL string

//go:embed runtime_status.sql
var runtimeStatusSQL string

//go:embed demo.sql
var demoSQL string

// SeedHook initializes domain data within the bootstrap or demo transaction.
type SeedHook func(ctx context.Context, tx *sql.Tx) error

// Migrate upgrades the shared database and publishes the pending grants.
func Migrate(ctx context.Context, db *sql.DB, hooks ...SeedHook) error {
	return migrateShared(ctx, db, sharedPlan, indexRecovery{}, currentGrantVersions(), installServices, hooks...)
}

type indexRecovery struct {
	version int64
	oid     uint32
}

// RecoverIndex only completes the selected pending migration under the session lock.
func RecoverIndex(ctx context.Context, db *sql.DB, version int64, confirmedOID uint32) error {
	if version <= 0 {
		return migrate.ErrHistory
	}
	return migrateShared(ctx, db, sharedPlan, indexRecovery{version, confirmedOID}, currentGrantVersions(), installServices)
}

func installServices(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, serviceGrantsSQL)
	return err
}

func migrateShared(ctx context.Context, db *sql.DB, plan migrate.Plan, recovery indexRecovery, versions map[string]grantVersion, services SeedHook, hooks ...SeedHook) error {
	if planError != nil {
		return planError
	}
	plan.Check = func(ctx context.Context, tx *sql.Tx) error { return checkInstalled(ctx, tx, versions) }
	plan.Initialize = initializeViews
	plan.Refresh = func(ctx context.Context, tx *sql.Tx) error {
		if err := services(ctx, tx); err != nil {
			return fmt.Errorf("install service grants: %w", err)
		}
		if err := installViews(ctx, tx, versions); err != nil {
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
	var err error
	if recovery.version != 0 {
		err = plan.RecoverWithOID(ctx, db, recovery.version, recovery.oid)
	} else {
		err = plan.Apply(ctx, db)
	}
	if errors.Is(err, migrate.ErrPending) {
		return fmt.Errorf("%w: %w", RuntimeMigrationPending, err)
	}
	if errors.Is(err, migrate.ErrHistory) {
		return fmt.Errorf("%w: %w", RuntimeSchemaBehind, err)
	}
	return err
}

// With a longer chain, expose the new ledger and Contract floor without
// offering provision any grants beyond those already active on the volume.
func initializeViews(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `CREATE VIEW runtime_service_grants_desired AS SELECT * FROM runtime_active_grants`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, runtimeStatusSQL)
	return err
}

func installViews(ctx context.Context, tx *sql.Tx, versions map[string]grantVersion) error {
	payload, err := grantPayload(versions)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, strings.Replace(desiredSQL, "$versions${}$versions$", "$versions$"+string(payload)+"$versions$", 1)); err != nil {
		return fmt.Errorf("install desired grants: %w", err)
	}
	if _, err := tx.ExecContext(ctx, runtimeStatusSQL); err != nil {
		return fmt.Errorf("install runtime privilege checks: %w", err)
	}
	return checkInstalled(ctx, tx, versions)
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
