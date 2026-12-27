package archmap

import (
	"os"
	"path/filepath"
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
	return checkMigrationFile("fixture.sql", source)
}

func checkMigrationFile(file, source string) error {
	source = strings.ReplaceAll(source, "\r\n", "\n")
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return err
	}
	return checkSchemaSQL(file, source, tokens)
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
	if _, err := sharedSchema(root); err != nil {
		t.Fatal(err)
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
			if _, err := sharedSchema(root); err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), tc.want) {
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
		{"changed version", "0001_infra.sql", unknownVersion, "immutable"},
		{"unregistered template", "0001_future.sql", unknownVersion, "must be named 0001_infra.sql"},
		{"unregistered v3", "0001_custom.sql", "-- aster:template-version=3\nSELECT 1;", "must be named 0001_infra.sql"},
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

func TestSchemaFiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{"additional shared file", "migrations/0002_extra.sql"},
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
			if _, err := sharedSchema(root); err == nil {
				t.Fatalf("accepted %s", tc.path)
			}
		})
	}
}

func TestSQLTableOwnership(t *testing.T) {
	for _, groups := range []map[string]string{
		{"one": "items items"},
		{"one": "items", "two": "items"},
	} {
		if _, err := invertSQLGroups(groups); err == nil || !strings.Contains(err.Error(), "items") {
			t.Fatalf("duplicate ownership accepted: %v", err)
		}
	}
	for _, tc := range []struct {
		name   string
		tables map[string]bool
		owners map[string]string
	}{
		{"missing", map[string]bool{"items": true}, nil},
		{"empty", map[string]bool{"items": true}, map[string]string{"items": ""}},
		{"stale", nil, map[string]string{"items": "one"}},
	} {
		if err := verifySQLPolicy(tc.tables, tc.owners, "table"); err == nil || !strings.Contains(err.Error(), "items") {
			t.Errorf("%s ownership accepted: %v", tc.name, err)
		}
	}
}

func TestTableDefinitionsRequireOneOwner(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(filepath.Join(root, ActiveSchemaPath), os.DirFS(filepath.Join("../..", ActiveSchemaPath))); err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile(filepath.Join(root, ActiveBaselineSQL))
	if err != nil {
		t.Fatal(err)
	}
	writeMigrationFixture(t, root, ActiveSchemaPath+"/sample/migrations/0001_unrelated.sql", "CREATE TABLE unrelated(id int);")
	if _, err := InspectSQLInventory(root); err != nil {
		t.Fatalf("service tables must stay outside the shared inventory: %v", err)
	}
	for _, table := range []string{"unregistered", "tenants"} {
		writeMigrationFixture(t, root, ActiveBaselineSQL, string(ddl)+"\nCREATE TABLE "+table+"(id int);")
		if _, err := InspectSQLInventory(root); err == nil || !strings.Contains(err.Error(), "missing or duplicate ownership for table "+table) {
			t.Fatalf("accepted table %s: %v", table, err)
		}
	}
}

func TestSQLInventory(t *testing.T) {
	inventory, err := InspectSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	if inventory.SQLFile != ActiveBaselineSQL || inventory.Ledger.Name != "schema_migrations" {
		t.Fatalf("unexpected schema source %s and ledger %s", inventory.SQLFile, inventory.Ledger.Name)
	}
	if !slices.ContainsFunc(inventory.Functions, func(fn SQLFunction) bool {
		return fn.Name == "enqueue_cross_project_node_start_jobs" &&
			slices.Equal(fn.TransitiveWrites, []string{"cross_project_node_start_jobs"}) && slices.Contains(fn.Reads, "records")
	}) {
		t.Fatal("missing planning routine effects")
	}
	if !slices.ContainsFunc(inventory.ForeignKeys, func(key SQLForeignKey) bool {
		return key.Table == "event_log_positions" && key.Owner == "eventkit" &&
			key.Referenced == "event_log_streams" && key.ReferencedOwner == "eventkit" &&
			slices.Equal(key.Columns, []string{"tenant_id", "scope_kind", "scope_id"}) &&
			slices.Equal(key.ReferencedColumns, key.Columns)
	}) {
		t.Fatal("missing event log foreign key")
	}
}

func TestMigrationControlsTransaction(t *testing.T) {
	for _, sql := range []string{"BEGIN; SELECT 1;", "SELECT 1; COMMIT", "ROLLBACK", "END", "START TRANSACTION", "PREPARE TRANSACTION 'x'"} {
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
		`UPDATE ONLY public."schema_migrations" SET checksum = 'changed';`,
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
		t.Fatal("missing BEGIN ATOMIC function")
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
