package archmap

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func writeMigrationFixture(t *testing.T, root, path, source string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
}

func checkMigrationSQL(source string) error {
	return checkMigrationFile(ActiveSchemaPath+"/sample/migrations/0001_baseline.sql", source)
}

func infraTemplateFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../..", InfraTemplateSQL))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n")
}

func TestOneBaselinePerDatabase(t *testing.T) {
	template := infraTemplateFixture(t)
	const local = ActiveSchemaPath + "/sample/migrations/0001_baseline.sql"
	for _, tc := range []struct{ name, file, body, want string }{
		{"template and domain", local, template + "CREATE TABLE sample_items(id text);", ""},
		{"service missing template", local, "SELECT 1;", "expected " + InfraTemplateSQL},
		{"template in shared", ActiveBaselineSQL, template, "cannot install"},
		{"extra shared file", ActiveSchemaPath + "/migrations/extra.sql", "SELECT 1;", "expected only"},
		{"extra service file", ActiveSchemaPath + "/sample/migrations/extra.sql", "SELECT 1;", "expected only"},
		{"empty", ActiveBaselineSQL, "-- empty", "empty baseline"},
		{"psql include", ActiveBaselineSQL, "\\ir ../template/0001_infra.sql", "psql commands"},
		{"unsafe template", InfraTemplateSQL, template + "DO 'BEGIN NULL; END';", "dollar quoting"},
		{"unsafe domain", local, template + "DROP TABLE schema_migrations;", "migration ledger"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeMigrationFixture(t, root, InfraTemplateSQL, strings.ReplaceAll(template, "\n", "\r\n"))
			writeMigrationFixture(t, root, ActiveBaselineSQL, "SELECT 1;")
			writeMigrationFixture(t, root, local, template)
			writeMigrationFixture(t, root, tc.file, tc.body)
			err := checkBaselines(root)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSharedInventoryExcludesServiceTables(t *testing.T) {
	root := t.TempDir()
	baseline, err := os.ReadFile(filepath.Join("../..", ActiveBaselineSQL))
	if err != nil {
		t.Fatal(err)
	}
	template := infraTemplateFixture(t)
	writeMigrationFixture(t, root, InfraTemplateSQL, template)
	writeMigrationFixture(t, root, ActiveSchemaPath+"/sample/migrations/0001_baseline.sql", template+"CREATE TABLE unrelated(id int);")
	writeMigrationFixture(t, root, ActiveSchemaPath+"/demo.sql", "SELECT 1;")
	writeMigrationFixture(t, root, ActiveSchemaPath+"/migrate/ledger.go", `package migrate
const ledger = "CREATE TABLE schema_migrations (name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())"
func install() { exec("INSERT INTO schema_migrations (name,checksum) VALUES ($1,$2)") }
`)
	writeMigrationFixture(t, root, ActiveBaselineSQL, string(baseline))
	inventory, err := InspectServiceSQLInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range inventory.Tables {
		if IsRetiredEventTable(table.Name) {
			t.Errorf("retired table %s in active inventory", table.Name)
		}
	}
	if !slices.ContainsFunc(inventory.ForeignKeys, func(key SQLForeignKey) bool {
		return key.Table == "event_log_positions" && key.Owner == "eventkit" &&
			key.Referenced == "event_log_streams" && key.ReferencedOwner == "eventkit" &&
			key.Constraint == "event_log_positions_stream_fkey" &&
			slices.Equal(key.Columns, []string{"tenant_id", "scope_kind", "scope_id"}) &&
			slices.Equal(key.ReferencedColumns, key.Columns)
	}) {
		t.Fatal("missing event log foreign key")
	}
	if inventory.Ledger.Source != ActiveSchemaPath+"/migrate/ledger.go:2" || len(inventory.WritePaths) != 1 ||
		inventory.WritePaths[0].Entry != "migrate" || inventory.WritePaths[0].Function != "install" ||
		!slices.Equal(inventory.WritePaths[0].Tables, []string{"schema_migrations"}) {
		t.Fatalf("unexpected executor inventory: %+v %+v", inventory.Ledger, inventory.WritePaths)
	}
	writeMigrationFixture(t, root, ActiveBaselineSQL, string(baseline)+"\n-- changed\n")
	changed, err := InspectSQLInventory(root)
	if err != nil || inventory.SQLSHA256 == changed.SQLSHA256 {
		t.Fatalf("baseline digest unchanged: %v", err)
	}
	writeMigrationFixture(t, root, ActiveBaselineSQL, string(baseline)+"\nCREATE TABLE unregistered(id int);")
	if _, err := InspectSQLInventory(root); err == nil || !strings.Contains(err.Error(), "unregistered") {
		t.Fatalf("unowned table: %v", err)
	}
}

func TestWritePathsIncludeUnreferencedSchemaPackages(t *testing.T) {
	root := t.TempDir()
	writeMigrationFixture(t, root, ActiveSchemaPath+"/demo.sql", "SELECT 1;")
	writeMigrationFixture(t, root, ActiveSchemaPath+"/migrate/ledger.go", `package migrate
const ledger = "CREATE TABLE schema_migrations (name text PRIMARY KEY,checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())"`)
	for _, name := range []string{"identity", "sample"} {
		writeMigrationFixture(t, root, ActiveSchemaPath+"/"+name+"/assets.go", `package assets
const change = "UPDATE schema_migrations SET checksum = 'wrong'"
func hidden() { exec("DELETE FROM file_objects") }`)
	}
	_, paths, err := inspectSQLWritePaths(root, ActiveSchemaPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"identity", "sample"} {
		for line, table := range map[string]string{"2": "schema_migrations", "3": "file_objects"} {
			source := ActiveSchemaPath + "/" + name + "/assets.go:" + line
			if !slices.ContainsFunc(paths, func(path SQLWritePath) bool {
				return path.Source == source && path.Entry == "migrate" && slices.Equal(path.Tables, []string{table})
			}) {
				t.Errorf("missing write to %s at %s: %+v", table, source, paths)
			}
		}
	}
}

func TestSQLWritesDistinguishesMutationsFromQuotedContentAndLocks(t *testing.T) {
	source := `/* DELETE FROM hidden; /* nested */ */
WITH changed AS (UPDATE ONLY public."records" AS r SET title=$1 RETURNING id),
       removed AS (DELETE FROM search_documents USING changed RETURNING object_id)
INSERT INTO records SELECT id, 'DROP TABLE x; UPDATE other SET ok=false' FROM changed
ON CONFLICT (id) DO UPDATE SET title=EXCLUDED.title;
SELECT * FROM records FOR UPDATE;
SELECT * FROM records FOR NO KEY UPDATE;
SELECT $$INSERT INTO not_a_write$$;
COPY records(id) FROM STDIN;
MERGE INTO views USING changed ON true WHEN MATCHED THEN DELETE;
TRUNCATE TABLE ONLY message_quarantine, public.message_inbox;
DELETE FROM `
	writes, err := SQLWrites(source)
	want := []SQLWrite{
		{Operation: "update", Table: "public.records", Line: 2},
		{Operation: "delete", Table: "search_documents", Line: 3},
		{Operation: "insert", Table: "records", Line: 4},
		{Operation: "copy", Table: "records", Line: 9},
		{Operation: "merge", Table: "views", Line: 10},
		{Operation: "truncate", Table: "message_quarantine", Line: 11},
		{Operation: "truncate", Table: "public.message_inbox", Line: 11},
		{Operation: "delete", Line: 12},
	}
	if err != nil || !reflect.DeepEqual(writes, want) {
		t.Fatalf("SQLWrites = %#v, %v, want %#v", writes, err, want)
	}
}

func TestActiveSQLInventory(t *testing.T) {
	inventory, err := InspectSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	counts := inventory.Counts
	if inventory.SQLFile != ActiveBaselineSQL {
		t.Fatalf("active inventory uses %q, want %q", inventory.SQLFile, ActiveBaselineSQL)
	}
	if counts.Tables != 231 || counts.Functions != 62 || counts.Triggers != 44 || counts.ForeignKeys != 450 ||
		!reflect.DeepEqual(counts.TriggerTier, map[string]int{"A": 20, "B": 24, "C": 0}) ||
		inventory.Ledger.Name != "schema_migrations" {
		t.Fatalf("unexpected PostgreSQL inventory: %+v", counts)
	}
	var foundPlanningWrite, foundDynamicGoWrite bool
	var foundHolidayCalSeed, foundHolidayDaysSeed bool
	for _, function := range inventory.Functions {
		if function.Name == "enqueue_cross_project_node_start_jobs" &&
			slices.Equal(function.TransitiveWrites, []string{"cross_project_node_start_jobs"}) &&
			slices.Contains(function.Reads, "records") {
			foundPlanningWrite = true
		}
	}
	for _, path := range inventory.WritePaths {
		if path.Kind == "dynamic-go" {
			foundDynamicGoWrite = true
		}
		if path.Function == "SeedBuiltinHolidayCalendars" && path.Entry == "migrate" && path.Operation == "insert" {
			if slices.Equal(path.Tables, []string{"platform_holiday_calendars"}) {
				foundHolidayCalSeed = true
			}
			if slices.Equal(path.Tables, []string{"platform_holiday_calendar_days"}) {
				foundHolidayDaysSeed = true
			}
		}
	}
	if !foundPlanningWrite || foundDynamicGoWrite || !foundHolidayCalSeed || !foundHolidayDaysSeed {
		t.Fatalf("unexpected SQL inventory effects: planning write=%t dynamicGo=%t holiday seed=(%t,%t)",
			foundPlanningWrite, foundDynamicGoWrite, foundHolidayCalSeed, foundHolidayDaysSeed)
	}
}

func TestInspectSQLGoFileResolvesLegacyDynamicPlanningTeamMappings(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "internal", "store")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	const src = `package store
import (
	"context"
	"database/sql"
)
func commitPlanningTeam(ctx context.Context, tx *sql.Tx) error {
	for _, mapping := range []struct{ table, column string }{
		{"tenant_planning_team_members", "member_id"},
		{"tenant_planning_team_departments", "department_id"},
		{"tenant_planning_team_spaces", "space_id"},
	} {
		_, _ = tx.ExecContext(ctx, "DELETE FROM "+mapping.table+" WHERE true")
		_, _ = tx.ExecContext(ctx, "INSERT INTO "+mapping.table+" VALUES (1)")
	}
	return nil
}
`
	if err := os.WriteFile(filepath.Join(path, "planning_teams.go"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	items, _, err := inspectSQLGoFile(root, "internal/store/planning_teams.go", false)
	if err != nil {
		t.Fatal(err)
	}
	wantTables := []string{"tenant_planning_team_departments", "tenant_planning_team_members", "tenant_planning_team_spaces"}
	if len(items) != 2 || items[0].Kind != "dynamic-go" || items[0].Operation != "delete" ||
		items[1].Operation != "insert" || !slices.Equal(items[0].Tables, wantTables) || !slices.Equal(items[1].Tables, wantTables) {
		t.Fatalf("unexpected dynamic-go write paths: %+v", items)
	}
}

func TestInspectRuntimeSQLLockTableEnforcesTargetsAndMode(t *testing.T) {
	effects, err := InspectRuntimeSQL(
		`LOCK TABLE message_inbox, public.message_quarantine IN SHARE ROW EXCLUSIVE MODE`,
		nil, nil,
	)
	if err != nil {
		t.Fatalf("InspectRuntimeSQL valid LOCK TABLE: %v", err)
	}
	want := []SQLWrite{
		{Operation: "lock", Table: "message_inbox", Line: 1},
		{Operation: "lock", Table: "public.message_quarantine", Line: 1},
	}
	if !reflect.DeepEqual(effects.Writes, want) {
		t.Fatalf("LOCK TABLE writes = %#v, want %#v", effects.Writes, want)
	}
	for _, bad := range []string{
		`LOCK TABLE`,
		`LOCK TABLE message_inbox IN BOGUS MODE`,
		`LOCK TABLE message_inbox EXTRA`,
	} {
		if _, err := InspectRuntimeSQL(bad, nil, nil); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestLedgerDefinitionBelongsToExecutor(t *testing.T) {
	for _, path := range []string{"/migrate.go", "/identity/asset.go", "/sample/asset.go"} {
		root := t.TempDir()
		writeMigrationFixture(t, root, ActiveSchemaPath+path, "package schema\nfunc Migrate(){exec(\"CREATE TABLE schema_migrations (name text)\")}")
		if _, _, err := inspectSQLGoFile(root, ActiveSchemaPath+path, false); err == nil {
			t.Errorf("%s accepted ledger", path)
		}
	}
	for _, sql := range []string{"CREATE TABLE schema_migrations (name text)", "SELECT 1; ALTER TABLE public.schema_migrations ADD COLUMN extra int", "DROP TABLE schema_migrations"} {
		root := t.TempDir()
		writeMigrationFixture(t, root, ActiveBaselineSQL, sql)
		writeMigrationFixture(t, root, InfraTemplateSQL, infraTemplateFixture(t))
		if err := checkBaselines(root); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
}

func TestMigrationControlsTransaction(t *testing.T) {
	for _, sql := range []string{"BEGIN; SELECT 1;", "SELECT 1; COMMIT", "ROLLBACK", "END", "START TRANSACTION", "PREPARE TRANSACTION 'x'", "DROP INDEX CONCURRENTLY idx; SELECT 1;"} {
		if err := checkMigrationSQL(sql); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
	if err := checkMigrationSQL("DO $$ BEGIN PERFORM 1; END $$; SELECT 'COMMIT'; CREATE VIEW projection AS SELECT 1 AS value;"); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationLedgerWritesAndProcedures(t *testing.T) {
	for _, sql := range []string{
		"INSERT INTO schema_migrations DEFAULT VALUES;",
		`UPDATE ONLY public."schema_migrations" SET checksum = 'wrong';`,
		"WITH change AS (DELETE FROM public.schema_migrations RETURNING *) SELECT * FROM change;",
		"MERGE INTO schema_migrations AS m USING t ON true WHEN MATCHED THEN DELETE;",
		"TRUNCATE TABLE t, ONLY public.schema_migrations CASCADE;",
		"COPY schema_migrations FROM STDIN;",
		"CREATE VIEW runtime_schema_status AS SELECT checksum FROM schema_migrations;",
		"CREATE VIEW runtime_schema_status AS WITH changed AS (UPDATE schema_migrations SET checksum='bad' RETURNING name) SELECT * FROM changed;",
		"DO $$ BEGIN DROP TABLE public.schema_migrations; END $$;",
		"DO LANGUAGE plpgsql 'BEGIN DELETE FROM schema_migrations; END';",
		"DO $$ BEGIN DO $x$ BEGIN TRUNCATE schema_migrations; END $x$; END $$;",
		"CREATE OR REPLACE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $fn$ BEGIN ALTER TABLE schema_migrations ADD COLUMN x int; END $fn$;",
		"CREATE PROCEDURE p() LANGUAGE sql AS 'UPDATE schema_migrations SET checksum=NULL';",
		"DO $$ BEGIN EXECUTE 'DELETE FROM schema_' || 'migrations'; END $$;",
		"DO $$ BEGIN EXECUTE format('DROP TABLE %I', target); END $$;",
		"DO 'BEGIN '\n'DELETE FROM schema_migrations; END';",
		"DO U&'BEGIN '\n'EXECUTE sql_text; END';",
		"CREATE PROCEDURE p() LANGUAGE sql AS U&'SELECT 1; '\n'TRUNCATE schema_migrations';",
		"DO LANGUAGE plpgsql E'BEGIN EXE' -- continued\r\n'CUTE sql_text; END';",
		"CREATE FUNCTION f() RETURNS void AS 'BEGIN DELETE FROM schema_'\n'migrations; END' LANGUAGE plpgsql;",
		"CREATE PROCEDURE p() LANGUAGE sql AS 'SELECT 1; '\n'TRUNCATE schema_migrations';",
		"DO $$ BEGIN DO 'BEGIN '\n'EXECUTE sql_text; END'; END $$;",
		"DO $$ BEGIN REVOKE EXECUTE ON FUNCTION f() FROM PUBLIC; EXECUTE sql_text; END $$;",
		"DO $$ BEGIN CREATE TRIGGER t AFTER UPDATE ON a EXECUTE FUNCTION f(); EXECUTE function(); END $$;",
		"CREATE FUNCTION f() RETURNS SETOF int LANGUAGE plpgsql AS $$ BEGIN RETURN QUERY EXECUTE sql_text; END $$;",
		"EXECUTE prepared_change;",
	} {
		if err := checkMigrationSQL(sql); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
	for _, sql := range []string{
		"SELECT 'DELETE FROM schema_migrations'; -- TRUNCATE schema_migrations",
		"DO $$ BEGIN RAISE NOTICE 'EXECUTE schema_migrations'; END $$;",
		"DO $$ BEGIN REVOKE EXECUTE ON FUNCTION f() FROM PUBLIC; GRANT EXECUTE ON FUNCTION f() TO app; END $$;",
		"DO LANGUAGE plpgsql $body$ BEGIN CREATE TRIGGER stamp AFTER UPDATE ON t EXECUTE FUNCTION touch(); END $body$;",
		"INSERT INTO t VALUES (1) ON CONFLICT DO NOTHING;",
		"SELECT 1 AS do;",
		"CREATE RULE ignore_update AS ON UPDATE TO t DO INSTEAD NOTHING;",
		"DO $$ BEGIN INSERT INTO t VALUES (1) ON CONFLICT (id) DO UPDATE SET id = 1; END $$;",
		"CREATE PROCEDURE p() LANGUAGE plpgsql AS $$ BEGIN CREATE OR REPLACE TRIGGER t AFTER UPDATE ON a EXECUTE PROCEDURE f(); END $$;",
		"DO $$ BEGIN RAISE NOTICE 'ordinary '\n'literal'; END $$;",
		"CREATE TRIGGER stamp AFTER UPDATE ON t FOR EACH ROW EXECUTE FUNCTION touch();",
	} {
		if err := checkMigrationSQL(sql); err != nil {
			t.Errorf("%q: %v", sql, err)
		}
	}
}

func TestMigrationRequiresDollarQuotedBodies(t *testing.T) {
	const hint = "use dollar quoting for procedure bodies"
	for _, body := range []string{
		"'BEGIN NULL; END'",
		`E'BEGIN\nREVOKE EXECUTE ON FUNCTION f() FROM PUBLIC; END;'`,
		`U&'BEGIN NULL; END'`,
		"'BEGIN '\n'NULL; END'",
	} {
		for _, prefix := range []string{
			"DO ", "DO LANGUAGE plpgsql ",
			"CREATE OR REPLACE PROCEDURE p() LANGUAGE plpgsql AS ",
			"CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS ",
		} {
			sql := prefix + body + ";"
			if err := checkMigrationSQL(sql); err == nil || !strings.Contains(err.Error(), hint) {
				t.Errorf("%s: want %q, got %v", sql, hint, err)
			}
		}
	}
	for _, sql := range []string{
		"DO $$ BEGIN DO 'BEGIN NULL; END'; END $$;",
		"DO $$ BEGIN CREATE FUNCTION f() RETURNS int AS 'SELECT 1' LANGUAGE sql; END $$;",
		"CREATE FUNCTION f() RETURNS int LANGUAGE sql RETURN 1;",
		"CREATE PROCEDURE p() LANGUAGE sql BEGIN ATOMIC SELECT 1; END;",
		"CREATE FUNCTION f() RETURNS int AS $$obj$$, 'symbol' LANGUAGE c;",
	} {
		if err := checkMigrationSQL(sql); err == nil || !strings.Contains(err.Error(), hint) {
			t.Errorf("%s: want %q, got %v", sql, hint, err)
		}
	}
}

func TestMigrationBaselineBodyException(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("../..", ActiveBaselineSQL))
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "CREATE FUNCTION automation_extract_node_plan_dates("
	_, rest, found := strings.Cut(string(raw), prefix)
	body, _, end := strings.Cut(rest, "END;")
	if !found || !end {
		t.Fatal("missing frozen BEGIN ATOMIC function")
	}
	definition := prefix + body + "END;"
	if err := checkMigrationFile(ActiveBaselineSQL, definition); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		checkMigrationSQL(definition),
		checkMigrationFile(ActiveBaselineSQL, strings.Replace(definition, "STABLE", "VOLATILE", 1)),
	} {
		if err == nil || !strings.Contains(err.Error(), "use dollar quoting for procedure bodies") {
			t.Errorf("expected a dollar quoting error for copied or edited baseline function, got %v", err)
		}
	}
}

func TestFunctionInventoryRecognizesStaticExecute(t *testing.T) {
	tokens, err := tokenizeSQL(`CREATE FUNCTION setup() RETURNS void LANGUAGE plpgsql AS $$
	BEGIN
		REVOKE EXECUTE ON FUNCTION f() FROM PUBLIC;
		REVOKE GRANT OPTION FOR EXECUTE ON FUNCTION f() FROM users;
		CREATE TRIGGER t AFTER UPDATE ON a EXECUTE FUNCTION f();
		PERFORM 1 FROM tenants;
	END $$;`, 1)
	if err != nil {
		t.Fatal(err)
	}
	definition := sqlDefinition{name: "setup", tokens: tokens, start: 3}
	routine, err := inspectSQLFunction(definition, "platform", nil, nil, serviceSQLReads)
	if err != nil || len(routine.Dynamic) != 0 {
		t.Fatalf("static trigger or privilege classified as dynamic SQL: %+v, %v", routine.Dynamic, err)
	}
	if !slices.Equal(routine.Reads, []string{"tenants"}) {
		t.Fatalf("expected only the query after REVOKE to read a table, got %v", routine.Reads)
	}
}
