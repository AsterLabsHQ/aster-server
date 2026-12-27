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
	return checkMigrationFile(ActiveSchemaPath+"/migrations/0003_test.sql", source)
}

func infraTemplateFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../..", InfraTemplateSQL))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n")
}

func TestInfrastructureTemplate(t *testing.T) {
	root := t.TempDir()
	source := infraTemplateFixture(t)
	const serviceCopy = ActiveSchemaPath + "/sample/migrations/0001_infra.sql"
	writeMigrationFixture(t, root, ActiveBaselineSQL, "SELECT 1;")
	writeMigrationFixture(t, root, InfraTemplateSQL, strings.ReplaceAll(source, "\n", "\r\n"))
	writeMigrationFixture(t, root, serviceCopy, strings.ReplaceAll(source, "\n", "\r\n"))
	paths, err := sharedMigrationPaths(root)
	if err != nil || !slices.Equal(paths, []string{ActiveBaselineSQL}) {
		t.Fatalf("shared migrations = %v, %v", paths, err)
	}
	for _, sql := range []string{source, "\\ir ../template/0001_infra.sql", "\\i 'internal/data/schema/template/0001_infra.sql'"} {
		if err := checkMigrationSQL(sql); err == nil {
			t.Error("shared migration accepted a service template")
		}
	}
	for _, file := range []string{InfraTemplateSQL, serviceCopy} {
		for _, tc := range []struct{ change, want string }{
			{"\n-- changed", "immutable"},
			{"\nDO 'BEGIN NULL; END';", "dollar quoting"},
			{"\nDROP TABLE schema_migrations;", "migration ledger"},
		} {
			writeMigrationFixture(t, root, file, source+tc.change)
			if _, err := sharedMigrationPaths(root); err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s change %q: got %v, want %q", file, tc.change, err, tc.want)
			}
		}
		writeMigrationFixture(t, root, file, source)
	}
}

func TestInfrastructureTemplateServiceCopy(t *testing.T) {
	source := infraTemplateFixture(t)
	_, body, _ := strings.Cut(source, "\n")
	unknownVersion := "-- aster:template-version=2\n" + body
	for _, tc := range []struct{ name, file, sql, want string }{
		{"CRLF", "0001_infra.sql", strings.ReplaceAll(source, "\n", "\r\n"), ""},
		{"missing header", "0001_infra.sql", body, "immutable"},
		{"header on second line", "0001_infra.sql", "\n" + source, "immutable"},
		{"changed version", "0001_infra.sql", unknownVersion, "unknown template version"},
		{"unregistered template", "0001_future.sql", unknownVersion, "unknown template version"},
		{"unregistered v3", "0001_custom.sql", "-- aster:template-version=3\nSELECT 1;", "unknown template version"},
		{"renamed", "0001_custom.sql", source, "must be named 0001_infra.sql"},
		{"renamed and edited", "0001_custom.sql", source + "\nSELECT 1;", "must be named 0001_infra.sql"},
		{"changed content", "0001_infra.sql", "-- aster:template-version=1\nSELECT 1;", "immutable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkMigrationFile(ActiveSchemaPath+"/sample/migrations/"+tc.file, tc.sql)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestMigrationChainsAreContiguousPerDatabase(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{"gap", "migrations/0003_expand.sql"},
		{"duplicate", "migrations/0001_other.sql"},
		{"wrong width", "migrations/002_expand.sql"},
		{"down", "migrations/0002_expand.down.sql"},
		{"invalid slug", "migrations/0002_BAD.sql"},
		{"service gap", "sample/migrations/0002_domain.sql"},
		{"service duplicate", "sample/migrations/0001_second.sql"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeMigrationFixture(t, root, ActiveBaselineSQL, "SELECT 1;")
			writeMigrationFixture(t, root, InfraTemplateSQL, infraTemplateFixture(t))
			writeMigrationFixture(t, root, ActiveSchemaPath+"/"+tc.path, "SELECT 1;")
			if tc.name == "service duplicate" {
				writeMigrationFixture(t, root, ActiveSchemaPath+"/sample/migrations/0001_first.sql", "SELECT 1;")
			}
			if _, err := sharedMigrationPaths(root); err == nil {
				t.Fatalf("accepted %s", tc.path)
			}
		})
	}
}

func TestRenameSQLTableConstraint(t *testing.T) {
	tokens := func(sql string) []sqlToken {
		t.Helper()
		result, err := tokenizeSQL(sql, 1)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	tables := []sqlDefinition{{name: "events", tokens: tokens("CREATE TABLE events (id int, CONSTRAINT events_pk PRIMARY KEY (id))"), start: 3}}
	rename := tokens("RENAME CONSTRAINT events_pk TO log_pk")
	if err := renameSQLTableObject("events", rename, tables, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := renameSQLTableObject("events", rename, tables, nil, nil); err == nil || !strings.Contains(err.Error(), "unknown constraint events_pk") {
		t.Fatalf("repeated rename of a missing key: %v", err)
	}
}

func TestSharedInventoryIncludesIncrementsButNotServiceTables(t *testing.T) {
	root := t.TempDir()
	baseline, err := os.ReadFile(filepath.Join("../..", ActiveBaselineSQL))
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range strings.Fields(`
		runtime_active_grants record_exports record_development_links record_batches
		member_notification_preferences member_personal_notifications connection_sign_ins
		external_identities identity_audit_events identity_connections tenant_sign_in_policies
		member_work_times identity_messages verification_challenges tenant_invitations
		invitation_role_jobs metric_work_item_status_spans metric_status_span_progress platform_settings
		tenant_emergency_accounts tenant_domains member_notification_mail_deliveries sprint_scope_entries
		record_moves record_presets record_comment_reactions record_comment_files project_access_requests
		member_project_access_notifications message_outbox message_relay_queue message_relay_streams
		message_inbox message_inbox_streams message_quarantine
	`) {
		baseline = append(baseline, "\nCREATE TABLE "+table+"(id int);"...)
	}
	writeMigrationFixture(t, root, ActiveBaselineSQL, string(baseline))
	writeMigrationFixture(t, root, ActiveSchemaPath+"/migrations/0003_events.sql", `
DROP TABLE event_projection_counts;
DROP TABLE event_projection_inbox;
DROP TABLE event_projection_quarantine;
ALTER TABLE event_projection_partition_offsets RENAME TO message_offsets;
ALTER TABLE event_relay_streams RENAME TO event_log_streams;
ALTER TABLE event_relay_queue RENAME TO event_log_positions;
ALTER TABLE event_log_positions RENAME CONSTRAINT event_relay_queue_tenant_id_scope_kind_scope_id_fkey TO event_log_positions_stream_fkey;
`)
	writeMigrationFixture(t, root, InfraTemplateSQL, infraTemplateFixture(t))
	writeMigrationFixture(t, root, ActiveSchemaPath+"/sample/migrations/0001_unrelated.sql", "CREATE TABLE unrelated(id int);")
	writeMigrationFixture(t, root, ActiveSchemaPath+"/sample/migrations/0002_domain.sql", "CREATE TABLE unrelated_domain(id int);")
	writeMigrationFixture(t, root, ActiveSchemaPath+"/demo.sql", "SELECT 1;")
	writeMigrationFixture(t, root, ActiveSchemaPath+"/migrate/ledger.go", `package migrate
const ledger = "CREATE TABLE IF NOT EXISTS schema_migrations (version bigint PRIMARY KEY)"
func record() { exec("INSERT INTO schema_migrations (version) VALUES (1)") }
`)
	const path = ActiveSchemaPath + "/migrations/0002_view.sql"
	writeMigrationFixture(t, root, path, `-- expand
CREATE VIEW migration_check AS SELECT id FROM tenants;
CREATE OR REPLACE FUNCTION project_scope_is_active() RETURNS void AS $setup$
BEGIN
	REVOKE EXECUTE ON FUNCTION f() FROM PUBLIC;
	CREATE TRIGGER t AFTER UPDATE ON tenants EXECUTE FUNCTION f();
	PERFORM 1 FROM tenants;
END
$setup$ LANGUAGE plpgsql;
CREATE OR REPLACE TRIGGER records_sync_field_clocks AFTER INSERT ON records
    FOR EACH ROW EXECUTE FUNCTION sync_record_field_clocks();
CREATE OR REPLACE FUNCTION project_scope_is_active(scope_tenant text, scope_project text) RETURNS boolean AS $check$
BEGIN
    RETURN true;
END;
$check$ LANGUAGE plpgsql;
CREATE VIEW replaced_check AS SELECT id FROM tenants;
CREATE OR REPLACE VIEW replaced_check AS SELECT id FROM projects;`)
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
		t.Fatal("missing renamed event log foreign key")
	}
	if !slices.ContainsFunc(inventory.Views, func(v SQLView) bool {
		return v.Name == "migration_check" && v.Source == path+":2" && slices.Equal(v.Reads, []string{"tenants"})
	}) {
		t.Fatal("missing incremental view or wrong source")
	}
	var replaced []SQLView
	for _, view := range inventory.Views {
		if view.Name == "replaced_check" {
			replaced = append(replaced, view)
		}
	}
	if len(replaced) != 1 || replaced[0].Source != path+":18" || !slices.Equal(replaced[0].Reads, []string{"projects"}) {
		t.Fatalf("replaced view = %+v", replaced)
	}
	index := slices.IndexFunc(inventory.Functions, func(fn SQLFunction) bool {
		return fn.Signature == "project_scope_is_active()"
	})
	if inventory.Counts.Functions != 63 || index < 0 {
		t.Fatalf("missing incremental function in %d functions", inventory.Counts.Functions)
	}
	fn := inventory.Functions[index]
	if fn.Source != path+":3" || fn.Language != "plpgsql" || fn.Owner != "authz" ||
		fn.DefinitionSHA256 == "" || !slices.Equal(fn.Reads, []string{"tenants"}) || len(fn.Dynamic) != 0 {
		t.Fatalf("unexpected incremental function: %+v", fn)
	}
	if !slices.ContainsFunc(inventory.Functions, func(fn SQLFunction) bool {
		return fn.Signature == "project_scope_is_active(scope_tenant text , scope_project text)" &&
			fn.Source == path+":12" && fn.Language == "plpgsql" && len(fn.Reads) == 0
	}) {
		t.Fatal("expected the replacement of the original signature alongside the new overload")
	}
	if !slices.ContainsFunc(inventory.Triggers, func(trigger SQLTrigger) bool {
		return trigger.Name == "records_sync_field_clocks" && trigger.Table == "records" &&
			trigger.Source == path+":10" && trigger.Events == "after insert" &&
			slices.Equal(trigger.Writes, []string{"record_field_clocks"})
	}) {
		t.Fatal("missing incremental trigger or wrong effects")
	}
	if inventory.Ledger.Source != ActiveSchemaPath+"/migrate/ledger.go:2" || len(inventory.WritePaths) != 1 ||
		inventory.WritePaths[0].Entry != "migrate" || inventory.WritePaths[0].Function != "record" ||
		!slices.Equal(inventory.WritePaths[0].Tables, []string{"schema_migrations"}) {
		t.Fatalf("unexpected executor inventory: %+v %+v", inventory.Ledger, inventory.WritePaths)
	}
	writeMigrationFixture(t, root, path, "-- changed\nCREATE VIEW migration_check AS SELECT id FROM tenants;")
	changed, err := InspectSQLInventory(root)
	if err != nil || inventory.SQLSHA256 == changed.SQLSHA256 {
		t.Fatalf("incremental content must change the registered digest: %v", err)
	}
	if inventory.Counts.Triggers != changed.Counts.Triggers || !reflect.DeepEqual(inventory.Counts.TriggerTier, changed.Counts.TriggerTier) {
		t.Fatal("trigger replacement changed inventory counts")
	}
	for _, invalid := range []string{"DROP TABLE missing;", "ALTER TABLE missing RENAME TO event_log_streams;"} {
		writeMigrationFixture(t, root, path, invalid)
		if _, err := InspectSQLInventory(root); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
	writeMigrationFixture(t, root, path, "CREATE TABLE unregistered(id int);")
	if _, err := InspectSQLInventory(root); err == nil || !strings.Contains(err.Error(), "unregistered") {
		t.Fatalf("unowned incremental table passed inventory: %v", err)
	}
}

func TestWritePathsIncludeUnreferencedSchemaPackages(t *testing.T) {
	root := t.TempDir()
	writeMigrationFixture(t, root, ActiveSchemaPath+"/demo.sql", "SELECT 1;")
	writeMigrationFixture(t, root, ActiveSchemaPath+"/migrate/ledger.go", `package migrate
const ledger = "CREATE TABLE IF NOT EXISTS schema_migrations (version bigint PRIMARY KEY)"`)
	for _, name := range []string{"identity", "sample"} {
		writeMigrationFixture(t, root, ActiveSchemaPath+"/"+name+"/assets.go", `package assets
const change = "UPDATE schema_migrations SET state = 'applied'"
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
		writeMigrationFixture(t, root, ActiveSchemaPath+path, "package schema\nfunc Migrate(){exec(\"CREATE TABLE IF NOT EXISTS schema_migrations (version bigint)\")}")
		if _, _, err := inspectSQLGoFile(root, ActiveSchemaPath+path, false); err == nil {
			t.Errorf("%s accepted ledger", path)
		}
	}
	for _, sql := range []string{"CREATE TABLE schema_migrations (version bigint)", "SELECT 1; ALTER TABLE public.schema_migrations ADD COLUMN extra int", "DROP TABLE schema_migrations"} {
		root := t.TempDir()
		writeMigrationFixture(t, root, ActiveBaselineSQL, sql)
		writeMigrationFixture(t, root, InfraTemplateSQL, infraTemplateFixture(t))
		if _, err := sharedMigrationPaths(root); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
}

func TestMigrationControlsTransaction(t *testing.T) {
	for _, sql := range []string{"BEGIN; SELECT 1;", "SELECT 1; COMMIT", "ROLLBACK", "END", "START TRANSACTION", "PREPARE TRANSACTION 'x'", "-- aster:no-transaction=true\nDROP INDEX CONCURRENTLY idx; SELECT 1;"} {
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
		`UPDATE ONLY public."schema_migrations" SET state = 'applied';`,
		"WITH change AS (DELETE FROM public.schema_migrations RETURNING *) SELECT * FROM change;",
		"MERGE INTO schema_migrations AS m USING t ON true WHEN MATCHED THEN DELETE;",
		"TRUNCATE TABLE t, ONLY public.schema_migrations CASCADE;",
		"COPY schema_migrations FROM STDIN;",
		"CREATE VIEW runtime_schema_status AS SELECT checksum FROM schema_migrations;",
		"CREATE VIEW runtime_schema_status AS WITH changed AS (UPDATE schema_migrations SET version=2 RETURNING version) SELECT * FROM changed;",
		"DO $$ BEGIN DROP TABLE public.schema_migrations; END $$;",
		"DO LANGUAGE plpgsql 'BEGIN DELETE FROM schema_migrations; END';",
		"DO $$ BEGIN DO $x$ BEGIN TRUNCATE schema_migrations; END $x$; END $$;",
		"CREATE OR REPLACE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $fn$ BEGIN ALTER TABLE schema_migrations ADD COLUMN x int; END $fn$;",
		"CREATE PROCEDURE p() LANGUAGE sql AS 'UPDATE schema_migrations SET version=2';",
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

func TestMigrationGrantStateExceptionIsImmutable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("../..", ActiveSchemaPath, "migrations/0002_runtime_grant_state.sql"))
	if err != nil {
		t.Fatal(err)
	}
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if err := checkMigrationSQL(strings.ReplaceAll(source, "\n", "\r\n")); err != nil {
		t.Fatal(err)
	}
	if err := checkMigrationSQL(strings.Replace(source, "BEGIN", "BEGIN\nDELETE FROM schema_migrations;", 1)); err == nil {
		t.Fatal("modified grant state block retained the frozen exception")
	}
}

func TestMigrationDirectivePlacement(t *testing.T) {
	for _, sql := range []string{
		"--aster:no-transaction=true\nSELECT 1; SELECT 2;",
		"SELECT 1; -- aster:no-transaction=true",
		"SELECT 1;\n--aster:min-compatible-version=2",
		"--aster:no-transaction=yes\nSELECT 1;",
		"--aster:phase=expand\n-- aster:phase=contract\nSELECT 1;",
	} {
		if err := checkMigrationSQL(sql); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
	for _, sql := range []string{
		"SELECT '-- aster:no-transaction=true'; SELECT 2;",
		"SELECT $$--aster:no-transaction=true$$; SELECT 2;",
		"SELECT 1; /* -- aster:no-transaction=true */ SELECT 2;",
		"-- Example aster:no-transaction=true\nSELECT 1; SELECT 2;",
	} {
		if err := checkMigrationSQL(sql); err != nil {
			t.Errorf("%q: %v", sql, err)
		}
	}
}
