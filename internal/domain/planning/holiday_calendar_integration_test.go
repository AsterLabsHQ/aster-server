package planning_test

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/planning"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

func openPlanningTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable planning PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse ONES_TEST_DATABASE_URL: %v", err)
	}
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS extensions; CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA extensions`); err != nil {
		t.Fatalf("ensure pg_trgm extension: %v", err)
	}

	schema := pgx.Identifier{"ones_plan_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create temp schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Errorf("drop temp schema: %v", err)
		}
	})

	scoped := cfg.Copy()
	if scoped.RuntimeParams == nil {
		scoped.RuntimeParams = make(map[string]string)
	}
	scoped.RuntimeParams["search_path"] = schema + ",extensions,public"
	conn := stdlib.OpenDB(*scoped)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func baselineSQL(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "store", "migrations", "0001_baseline.sql"))
	if err != nil {
		t.Fatalf("read baseline SQL: %v", err)
	}
	return string(raw)
}

func applyMigrationWithSeed(ctx context.Context, conn *sql.DB, ddl string, seed func(context.Context, *sql.Tx) error) error {
	tx, err := conn.BeginTx(ctx, nil)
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
	var applied string
	err = tx.QueryRowContext(ctx, `SELECT checksum FROM schema_migrations WHERE name = '0001_baseline.sql'`).Scan(&applied)
	if err == sql.ErrNoRows {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, checksum) VALUES ('0001_baseline.sql', 'test')`); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := seed(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func requireDomainError(t *testing.T, err error, status int, code string) {
	t.Helper()
	got, ok := errs.As(err)
	if !ok || got.Status != status || got.Code != code {
		t.Fatalf("got error %v, want status=%d code=%q", err, status, code)
	}
}

func TestHolidayCalendarMigrationContractCRUDRBACAndSnapshotOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	conn := openPlanningTestDB(t, ctx)
	ddl := baselineSQL(t)

	// M3: Seed failure inside migration tx rolls back BOTH schema_migrations and tables atomically.
	err := applyMigrationWithSeed(ctx, conn, ddl, func(ctx context.Context, tx *sql.Tx) error {
		if err := planning.SeedBuiltinHolidayCalendars(ctx, tx); err != nil {
			return err
		}
		return errs.Conflict("injected_seed_failure", "force migration rollback")
	})
	if err == nil {
		t.Fatal("expected migration to fail when seed fails")
	}
	var ledgerExists bool
	if err := conn.QueryRowContext(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&ledgerExists); err != nil {
		t.Fatal(err)
	}
	if ledgerExists {
		t.Fatal("seed failure did not roll back schema_migrations ledger")
	}

	// M3: First migration on empty DB seeds built-in CN 2026 & 2027 calendars in the same transaction.
	if err := applyMigrationWithSeed(ctx, conn, ddl, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatalf("initial migration with seed failed: %v", err)
	}

	// Seed tenant, ordinary member, tenant admin, and platform admin directly in isolated schema.
	tenantID := "tenant-plan"
	if _, err := conn.ExecContext(ctx, `INSERT INTO tenants (id, slug, name) VALUES ($1, $1, 'Planning Tenant')`, tenantID); err != nil {
		t.Fatal(err)
	}
	createMember := func(memberID string, tenantAdmin, platformAdmin bool) authz.Subject {
		t.Helper()
		userID, err := platformid.NewString()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO users (id, name, status) VALUES ($1::uuid, $2, 'active')`, userID, memberID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id, name, kind) VALUES ($1, $2, $3::uuid, $2, 'human')`, tenantID, memberID, userID); err != nil {
			t.Fatal(err)
		}
		if tenantAdmin {
			if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id) VALUES ($1, $2)`, tenantID, memberID); err != nil {
				t.Fatal(err)
			}
		}
		if platformAdmin {
			if _, err := conn.ExecContext(ctx, `INSERT INTO platform_admins (user_id) VALUES ($1::uuid)`, userID); err != nil {
				t.Fatal(err)
			}
		}
		sub, err := authz.NewMemberSubject(tenantID, memberID)
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}

	ordinary := createMember("member-ordinary", false, false)
	tenantAdmin := createMember("member-tenant-admin", true, false)
	platformAdmin := createMember("member-platform-admin", false, true)
	installation, err := authz.NewInstallationSubject(tenantID, "app-1", "inst-1")
	if err != nil {
		t.Fatal(err)
	}

	txMgr := platformdb.NewTxManager(conn)
	svc := planning.NewHolidayCalendarService(txMgr)

	// Built-in calendars are readable by ordinary tenant members; installations are denied.
	summaries, err := svc.ListHolidayCalendars(ctx, ordinary)
	if err != nil || len(summaries) < 2 {
		t.Fatalf("ListHolidayCalendars = (%+v, %v)", summaries, err)
	}
	_, err = svc.ListHolidayCalendars(ctx, installation)
	requireDomainError(t, err, http.StatusForbidden, errs.CodeApplicationOperationDenied)

	cn2026, err := svc.HolidayCalendar(ctx, ordinary, "CN", 2026)
	if err != nil || cn2026.Revision != 1 || len(cn2026.Days) == 0 {
		t.Fatalf("HolidayCalendar(CN, 2026) = (%+v, %v)", cn2026, err)
	}

	// Non-platform admins cannot replace or delete.
	sample := planning.ReplaceHolidayCalendarInput{Days: []planning.HolidayCalendarDay{
		{Date: "2028-01-01", Working: false, Name: "元旦"},
	}}
	for _, denied := range []authz.Subject{ordinary, tenantAdmin, installation} {
		_, err = svc.ReplaceHolidayCalendar(ctx, denied, "US", 2028, sample)
		requireDomainError(t, err, http.StatusForbidden, errs.CodePlatformAdminRequired)
		err = svc.DeleteHolidayCalendar(ctx, denied, "CN", 2026)
		requireDomainError(t, err, http.StatusForbidden, errs.CodePlatformAdminRequired)
	}

	// Platform admin can create, replace (bumping revision), and delete; CLI operator import works too.
	created, err := svc.ReplaceHolidayCalendar(ctx, platformAdmin, "US", 2026, planning.ReplaceHolidayCalendarInput{Days: []planning.HolidayCalendarDay{
		{Date: "2026-07-04", Working: false, Name: "Independence Day"},
		{Date: "2026-01-01", Working: false, Name: "New Year's Day"},
	}})
	if err != nil || created.Revision != 1 || len(created.Days) != 2 || created.Days[0].Date != "2026-01-01" {
		t.Fatalf("ReplaceHolidayCalendar create = (%+v, %v)", created, err)
	}
	replaced, err := svc.ReplaceHolidayCalendar(ctx, platformAdmin, "US", 2026, planning.ReplaceHolidayCalendarInput{Days: []planning.HolidayCalendarDay{
		{Date: "2026-01-01", Working: false, Name: "New Year's Day"},
	}})
	if err != nil || replaced.Revision != 2 || len(replaced.Days) != 1 {
		t.Fatalf("ReplaceHolidayCalendar update = (%+v, %v)", replaced, err)
	}

	// M3: Re-running migration skips existing CN 2026 without bumping revision or overwriting edits.
	if err := applyMigrationWithSeed(ctx, conn, ddl, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatalf("repeat migration failed: %v", err)
	}
	stillCN2026, err := svc.HolidayCalendar(ctx, ordinary, "CN", 2026)
	if err != nil || stillCN2026.Revision != 1 {
		t.Fatalf("repeat migration altered CN 2026: %+v, %v", stillCN2026, err)
	}

	// Operator CLI import updates revision without needing a user subject.
	imported, err := svc.OperatorImportHolidayCalendar(ctx, "US", 2026, planning.ReplaceHolidayCalendarInput{Days: []planning.HolidayCalendarDay{
		{Date: "2026-12-25", Working: false, Name: "Christmas Day"},
	}})
	if err != nil || imported.Revision != 3 || len(imported.Days) != 1 || imported.Days[0].Date != "2026-12-25" {
		t.Fatalf("OperatorImportHolidayCalendar = (%+v, %v)", imported, err)
	}

	// M3: LoadRegionalHolidayLookupTx reuses caller's repeatable-read transaction snapshot.
	if err := txMgr.ReadOnly(ctx, func(tx *sql.Tx) error {
		before, err := planning.LoadRegionalHolidayLookupTx(ctx, tx, "US")
		if err != nil {
			return err
		}
		xmas, _ := time.Parse(time.DateOnly, "2026-12-25")
		if !before.HasYear(2026) {
			t.Fatalf("snapshot lookup missing US 2026")
		}
		if entry, ok := before.Find(planning.WorkCalendarDayNumber(xmas)); !ok || entry.Name != "Christmas Day" {
			t.Fatalf("snapshot lookup missing Christmas Day: %+v %t", entry, ok)
		}
		// Delete US 2026 in a concurrent committed transaction; active repeatable-read snapshot must NOT see deletion.
		if err := svc.DeleteHolidayCalendar(ctx, platformAdmin, "US", 2026); err != nil {
			return err
		}
		after, err := planning.LoadRegionalHolidayLookupTx(ctx, tx, "US")
		if err != nil {
			return err
		}
		if !after.HasYear(2026) {
			t.Fatalf("LoadRegionalHolidayLookupTx broke caller repeatable-read snapshot")
		}
		return nil
	}); err != nil {
		t.Fatalf("snapshot consistency check failed: %v", err)
	}

	// Deleting already-deleted US 2026 returns 404 holiday_calendar_not_found.
	err = svc.DeleteHolidayCalendar(ctx, platformAdmin, "US", 2026)
	requireDomainError(t, err, http.StatusNotFound, errs.CodeHolidayCalendarNotFound)
}
