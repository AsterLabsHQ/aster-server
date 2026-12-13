package importexport

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
)

func TestRecordImportBaselineSQLFunctionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openImportExportTestDB(t)

	// Verify 0001_baseline.sql double-load idempotency via schema.Migrate.
	mustImportFixture(t, schema.Migrate(ctx, db))

	// Verify all SQL functions in the migrated schema type-check under check_function_bodies = on.
	tx, err := db.BeginTx(ctx, nil)
	mustImportFixture(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `SET LOCAL check_function_bodies = on`)
	mustImportFixture(t, err)

	rows, err := tx.QueryContext(ctx, `SELECT p.proname, pg_get_functiondef(p.oid)
		FROM pg_proc p
		JOIN pg_namespace n ON n.oid = p.pronamespace
		JOIN pg_language l ON l.oid = p.prolang
		WHERE n.nspname = current_schema() AND l.lanname = 'sql'
		ORDER BY p.proname`)
	mustImportFixture(t, err)
	type fnDef struct{ name, sql string }
	var defs []fnDef
	for rows.Next() {
		var d fnDef
		mustImportFixture(t, rows.Scan(&d.name, &d.sql))
		defs = append(defs, d)
	}
	mustImportFixture(t, rows.Err())
	mustImportFixture(t, rows.Close())
	if len(defs) == 0 {
		t.Fatalf("expected baseline SQL functions in schema")
	}
	foundImportFn := false
	for _, d := range defs {
		if d.name == "project_customer_record_import_event" {
			foundImportFn = true
		}
		if _, err := tx.ExecContext(ctx, d.sql); err != nil {
			t.Fatalf("SQL function %s failed check_function_bodies=on: %v", d.name, err)
		}
	}
	if !foundImportFn {
		t.Fatalf("missing project_customer_record_import_event function in baseline")
	}
}
