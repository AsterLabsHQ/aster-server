package archmap

import (
	"slices"
	"strings"
	"testing"
)

func TestWritePathsIncludeUnreferencedSchemaPackages(t *testing.T) {
	root := t.TempDir()
	writeMigrationFixture(t, root, ActiveSchemaPath+"/demo.sql", "INSERT INTO users DEFAULT VALUES;")
	writeMigrationFixture(t, root, LedgerFile, "package migrate\nconst ledger = \""+LedgerDDL+"\"")
	for _, name := range []string{"identity", "sample"} {
		writeMigrationFixture(t, root, ActiveSchemaPath+"/"+name+"/assets.go", `package assets
const change = "UPDATE schema_migrations SET checksum = 'changed'"
func hidden() { exec("DELETE FROM file_objects") }`)
	}
	_, paths, err := inspectSQLWritePaths(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"identity", "sample"} {
		for line, table := range map[string]string{"2": "schema_migrations", "3": "file_objects"} {
			source := ActiveSchemaPath + "/" + name + "/assets.go:" + line
			if !slices.ContainsFunc(paths, func(path SQLWritePath) bool {
				return path.Source == source && path.Entry == "migrate" && path.Table == table
			}) {
				t.Errorf("missing write to %s at %s: %+v", table, source, paths)
			}
		}
	}
}

func TestLedgerDefinitionBelongsToExecutor(t *testing.T) {
	for _, path := range []string{"/migrate.go", "/migrate/other.go", "/identity/asset.go", "/sample/asset.go"} {
		root := t.TempDir()
		writeMigrationFixture(t, root, ActiveSchemaPath+path, "package schema\nfunc Migrate(){exec(\""+LedgerDDL+"\")}")
		if _, _, err := inspectSQLGoFile(root, ActiveSchemaPath+path); err == nil {
			t.Errorf("%s accepted ledger", path)
		}
	}
	for _, sql := range []string{
		strings.Replace(LedgerDDL, "checksum text NOT NULL", "checksum text", 1),
		LedgerDDL + "; DROP TABLE users",
		"ALTER TABLE schema_migrations ADD COLUMN extra int",
	} {
		root := t.TempDir()
		writeMigrationFixture(t, root, LedgerFile, "package migrate\nconst ledger = \""+sql+"\"")
		if _, _, err := inspectSQLGoFile(root, LedgerFile); err == nil {
			t.Errorf("accepted altered ledger %q", sql)
		}
	}
	for _, sql := range []string{LedgerDDL, "SELECT 1; ALTER TABLE public.schema_migrations ADD COLUMN extra int", "DROP TABLE schema_migrations"} {
		root := t.TempDir()
		writeMigrationFixture(t, root, ActiveBaselineSQL, sql)
		writeMigrationFixture(t, root, InfraTemplateSQL, infraTemplateFixture(t))
		if _, err := sharedSchema(root); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
}

func TestDemoWrites(t *testing.T) {
	root := t.TempDir()
	const file = ActiveSchemaPath + "/demo.sql"
	for _, sql := range []string{
		"SELECT 1;",
		"INSERT INTO users SELECT change_owner();",
		"INSERT INTO users DEFAULT VALUES ON CONFLICT DO UPDATE SET id=1;",
		"WITH deleted AS (DELETE FROM users RETURNING *) INSERT INTO users SELECT * FROM deleted;",
		"INSERT INTO users DEFAULT VALUES; DROP TABLE users;",
	} {
		writeMigrationFixture(t, root, file, sql)
		if _, _, err := inspectSQLWritePaths(root, map[string]bool{"change_owner": true}); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("expected demo write rejection for %q, got %v", sql, err)
		}
	}
}
