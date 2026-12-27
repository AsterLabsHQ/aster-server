package archguard

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestPackageWritesReportsTypeAndOwnershipErrors(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module example.org/fixture\n\ngo 1.26\n")
	writePackageFixture(t, root, "broken/broken.go", "package broken\nvar x = missingValue\n")
	writePackageFixture(t, root, "valid/writes.go", `package valid
import "database/sql"
func update(db *sql.DB) { db.Exec("UPDATE users SET active = true") }
`)
	managed := []ManagedPackage{
		{ImportPath: "example.org/fixture/broken", SQLMode: SQLReadOnly},
		{ImportPath: "example.org/fixture/valid", SQLMode: SQLOwned, Owner: "planning"},
	}
	registry := indexSQLRegistry(archmap.SQLInventory{Tables: []archmap.SQLTable{{Name: "users", Owner: "identity"}}})
	err := checkPackageWrites(t.Context(), root, managed, registry)
	for _, want := range []string{"undefined: missingValue", "table write ownership violation: example.org/fixture/valid cannot update users"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q alongside other package errors, got %v", want, err)
		}
	}
}

func TestSavepointSQLRequiresDBPackage(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module github.com/AsterLabsHQ/aster-server\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/db/tx.go", `package db
const create = "SAVEPOINT allowed"
const rollback = "ROLLBACK TO SAVEPOINT allowed"
const release = "RELEASE SAVEPOINT allowed"
`)
	writePackageFixture(t, root, "internal/data/planning/write.go", `package planning
const prefix = "  sAvE"
const create = prefix + "PoInT denied"
const rollback = "ROLLBACK\nTO denied"
const release = "/* test */ RELEASE SAVEPOINT denied"
const query = "SELECT 'SAVEPOINT text'"
`)
	writePackageFixture(t, root, "internal/data/planning/write_test.go", `package planning
const fixture = "SAVEPOINT allowed"
`)
	writePackageFixture(t, root, "tools/bench/run.go", `package bench
const rollback = "ROLLBACK TO SAVEPOINT denied"
`)
	managed := []ManagedPackage{
		{ImportPath: modulePath + "internal/data/db", SQLMode: SQLOwned},
		{ImportPath: modulePath + "internal/data/planning", SQLMode: SQLOwned},
		{ImportPath: modulePath + "tools/bench", SQLMode: SQLUnmanaged},
	}
	err := checkPackageWrites(t.Context(), root, managed, writeRegistry{})
	if err == nil {
		t.Fatal("expected savepoint violations")
	}
	for _, location := range []string{"write.go:3", "write.go:4", "write.go:5", "run.go:2"} {
		if !strings.Contains(err.Error(), location+": use db.WithSavepoint") {
			t.Errorf("missing violation at %s in %v", location, err)
		}
	}
	if strings.Contains(err.Error(), "tx.go:") || strings.Contains(err.Error(), "write_test.go:") || strings.Contains(err.Error(), "write.go:6:") {
		t.Fatalf("unexpected diagnostics: %v", err)
	}
}

func TestArchitectureRejectsCrossOwnerSQL(t *testing.T) {
	root := copyArchitectureFixture(t)
	const path = "internal/data/planning/writes.go"
	writePackageFixture(t, root, path, `package planning

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

func insert(ctx context.Context, tx *sql.Tx) *sql.Row {
	const target = "tenants"
	return tx.QueryRowContext(ctx, "INSERT INTO " + target + " (id, name, slug) VALUES ($1, $2, $3) RETURNING id", "t", "T", "t")
}

func update(ctx context.Context, tx *sql.Tx) (sql.Result, error) {
	statement := "UPDATE records r SET title=$1 WHERE " +
		(authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Param(3), authzsql.Active))
	return tx.ExecContext(ctx, statement, "Title", "member", false)
}

func quotedPredicate(ctx context.Context, tx *sql.Tx) *sql.Row {
	statement := "SELECT '" + authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active) + "'"
	return tx.QueryRowContext(ctx, statement)
}

func predicateAsTarget(ctx context.Context, tx *sql.Tx) (sql.Result, error) {
	statement := "UPDATE " + authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active) + " SET title=$1"
	return tx.ExecContext(ctx, statement, "Title")
}
`)
	const readPath = "internal/data/query/workitems/query.go"
	writePackageFixture(t, root, readPath, `package workitems

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

func visible(ctx context.Context, tx *sql.Tx) *sql.Row {
	predicate := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(1), authzsql.Param(2), authzsql.Active)
	statement := ("SELECT r.id FROM records r WHERE " + predicate) + " LIMIT 1"
	return tx.QueryRowContext(ctx, statement, "member", false)
}
`)
	check := func(wants ...string) {
		t.Helper()
		err := CheckArchitecture(t.Context(), root)
		if len(wants) == 0 {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		for _, want := range wants {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("wanted architecture error %q, got %v", want, err)
			}
		}
		if strings.Contains(err.Error(), "internal/data/query/workitems/query.go:") {
			t.Fatalf("typed authorization expression failed the read-only check: %v", err)
		}
	}
	check(
		"QueryRowContext: table write ownership violation: github.com/AsterLabsHQ/aster-server/internal/data/planning cannot insert tenants",
		"ExecContext: table write ownership violation: github.com/AsterLabsHQ/aster-server/internal/data/planning cannot update records",
		"authorization SQL predicate must be an independent, unquoted token",
		"authorization SQL predicate must begin at a Boolean clause or operator",
	)
	writePackageFixture(t, root, path, `package planning

import (
	"context"
	"database/sql"
)

func insert(ctx context.Context, tx *sql.Tx) *sql.Row {
	return tx.QueryRowContext(ctx, "INSERT INTO platform_holiday_calendars (region, year, revision) VALUES ($1, $2, $3) RETURNING region", "SG", 2026, 1)
}
`)
	check()

	const pathSQL = archmap.ActiveBaselineSQL
	migration, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(pathSQL)))
	if err != nil {
		t.Fatal(err)
	}
	before := "records_sync_field_clocks AFTER INSERT OR UPDATE OF attributes ON records"
	after := "records_sync_field_clocks BEFORE INSERT OR UPDATE OF attributes ON records"
	if !strings.Contains(string(migration), before) {
		t.Fatalf("trigger for drift fixture is missing")
	}
	writePackageFixture(t, root, pathSQL, strings.Replace(string(migration), before, after, 1))
	check("active "+archmap.ActiveBaselineSQL+" differs from the registered schema digest",
		"active trigger records.records_sync_field_clocks differs from the register")
}

func copyArchitectureFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join("..", "..")
	for _, directory := range []string{"api", "cmd", "internal", "pkg", "tools", "test"} {
		if err := os.CopyFS(filepath.Join(root, directory), os.DirFS(filepath.Join(source, directory))); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"go.mod", "go.sum", tableRegistryPath, activeTableRegistryPath, activeWritePathsPath, serviceRegistryPath} {
		data, err := os.ReadFile(filepath.Join(source, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		writePackageFixture(t, root, file, string(data))
	}
	return root
}

func TestSchemaSQLGuardAcceptsOnlyRegisteredExecutionSites(t *testing.T) {
	repo := filepath.Join("..", "..")
	registry, err := checkSQLRegistry(repo)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, file := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(repo, file))
		if err != nil {
			t.Fatal(err)
		}
		writePackageFixture(t, root, file, string(data))
	}
	packagePath := filepath.FromSlash(archmap.ActiveSchemaPath)
	if err := os.CopyFS(filepath.Join(root, packagePath), os.DirFS(filepath.Join(repo, packagePath))); err != nil {
		t.Fatal(err)
	}
	managed := []ManagedPackage{{ImportPath: schemaImport, SQLMode: SQLOwned, Owner: "platform"}}
	if err := checkPackageWrites(t.Context(), root, managed, registry); err != nil {
		t.Fatalf("registered schema SQL should pass: %v", err)
	}

	writePackageFixture(t, root, archmap.ActiveSchemaPath+"/extra.go", `package schema

import (
	"context"
	"database/sql"
)

func assignGrants() { serviceGrantsSQL = "SELECT 1" }

func unrelatedSQL(ctx context.Context, tx *sql.Tx) {
	_, _ = tx.ExecContext(ctx, demoSQL)
	_, _ = tx.ExecContext(ctx, "UPDATE tenants SET name = $1", "changed")
}
`)
	const readiness = archmap.ActiveSchemaPath + "/runtime_schema.go"
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(readiness)))
	if err != nil {
		t.Fatal(err)
	}
	writePackageFixture(t, root, readiness, strings.Replace(string(data), `"runtime_schema_status"`, `"other_view"`, 1))
	if err := checkPackageWrites(t.Context(), root, managed, registry); err == nil {
		t.Fatal("unregistered or mutable schema SQL passed the gate")
	} else {
		for _, want := range []string{
			"migrate.go:", "runtime_schema.go:", "extra.go:",
			"opaque SQL statement", "cannot update tenants",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("expected %q in guard errors: %v", want, err)
			}
		}
	}
}

func TestMigrationPackagesRestrictSQLExecution(t *testing.T) {
	root := t.TempDir()
	const module = "github.com/AsterLabsHQ/aster-server"
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	var pkgs []listedPackage
	for _, name := range []string{"migrate", "identity", "sample"} {
		pkgs = append(pkgs, listedPackage{ImportPath: schemaImport + "/" + name})
	}
	managed, err := checkPackageDependencies(module, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	const ledger = `CREATE TABLE IF NOT EXISTS schema_migrations (
		version bigint PRIMARY KEY CHECK (version > 0),
		name text NOT NULL UNIQUE CHECK (name ~ '^[0-9]{4}_[a-z0-9_]+\.sql$'),
		checksum text NOT NULL,
		min_compatible_version bigint NOT NULL DEFAULT 0 CHECK (min_compatible_version >= 0 AND min_compatible_version <= version),
		state text NOT NULL DEFAULT 'applied' CHECK (state IN ('applying', 'applied')),
		target_oid oid,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`
	writeSQL := func(pkg, name, statement string) {
		t.Helper()
		writePackageFixture(t, root, archmap.ActiveSchemaPath+"/"+pkg+"/"+name+".go",
			"package "+pkg+"\nimport (\"context\"; \"database/sql\")\nfunc "+name+"(ctx context.Context, tx *sql.Tx) {\n"+
				"const statement = "+strconv.Quote(statement)+"\ntx.ExecContext(ctx, statement)\n}\n")
	}
	writeSQL("migrate", "bootstrap", ledger)
	writeSQL("migrate", "modified", strings.Replace(ledger, "version > 0", "version >= 0", 1))
	writeSQL("migrate", "other", "CREATE TABLE other(id bigint)")
	writeSQL("migrate", "extra", ledger+"; DROP TABLE file_objects")
	writeSQL("migrate", "alter", "ALTER TABLE schema_migrations ADD COLUMN bad text")
	writePackageFixture(t, root, archmap.ActiveSchemaPath+"/migrate/discard.go", `package migrate
import ("database/sql"; "database/sql/driver")
func discard(c *sql.Conn) {
 c.Raw(func(any)error{return driver.ErrBadConn})
 c.Raw(func(conn any)error{println(conn);return driver.ErrBadConn})
 c.Raw(func(any)error{return nil})
}
`)
	for _, name := range []string{"identity", "sample"} {
		writeSQL(name, "updateLedger", "UPDATE schema_migrations SET state = 'applied'")
		writeSQL(name, "deleteFiles", "DELETE FROM file_objects")
	}
	registry := indexSQLRegistry(archmap.SQLInventory{
		Ledger: archmap.SQLTable{Name: "schema_migrations", Owner: "platform"},
		Tables: []archmap.SQLTable{{Name: "file_objects", Owner: "platform"}},
	})
	err = checkPackageWrites(t.Context(), root, managed, registry)
	if err == nil || strings.Contains(err.Error(), "bootstrap.go:") {
		t.Fatalf("expected only the exact ledger DDL to pass, got %v", err)
	}
	if strings.Count(err.Error(), "Raw: opaque SQL execution path") != 2 {
		t.Errorf("only an unconditional ErrBadConn may pass: %v", err)
	}
	for _, name := range []string{"modified", "other", "extra", "alter"} {
		if !strings.Contains(err.Error(), "migrate/"+name+".go:") {
			t.Errorf("missing DDL rejection for %s: %v", name, err)
		}
	}
	for _, name := range []string{"identity", "sample"} {
		if strings.Count(err.Error(), schemaImport+"/"+name+" cannot execute SQL directly") != 2 {
			t.Errorf("expected both platform writes rejected in %s: %v", name, err)
		}
	}
}

func TestSQLGateRecognizesTypedDatabaseEntrypointsAndOpaqueTargets(t *testing.T) {
	root := t.TempDir()
	for _, file := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join("..", "..", file))
		if err != nil {
			t.Fatal(err)
		}
		writePackageFixture(t, root, file, string(data))
	}
	writePackageFixture(t, root, "internal/data/planning/probes.go", `package planning

import (
	"context"
	"database/sql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func owned(ctx context.Context, tx *sql.Tx) *sql.Row {
	return (*sql.Tx).QueryRowContext(tx, ctx, "WITH wanted AS (SELECT 'SG' AS region) INSERT INTO platform_holiday_calendars (region, year, revision) SELECT region, 2026, 1 FROM wanted RETURNING region")
}

func crossCopy(ctx context.Context, tx pgx.Tx) (int64, error) {
	return tx.CopyFrom(ctx, pgx.Identifier{"public", "records"}, nil, nil)
}

func opaqueCopy(ctx context.Context, tx pgx.Tx, target pgx.Identifier) (int64, error) {
	return tx.CopyFrom(ctx, target, nil, nil)
}

func indirect(ctx context.Context, tx *sql.Tx) *sql.Row {
	return tx.QueryRowContext(ctx, "SELECT capture_cross_space_event_authorizations($1, $2, $3, $4)", "t", "e", "p", "q")
}

func opaque(ctx context.Context, tx *sql.Tx, fragment string) (sql.Result, error) {
	statement := "UPDATE platform_holiday_calendars SET revision=1"
	statement += fragment
	return tx.ExecContext(ctx, statement)
}

func archivedMethod(ctx context.Context, tx *sql.Tx) (sql.Result, error) {
	execute := tx.ExecContext
	return execute(ctx, "SELECT 1")
}

type executor interface { ExecContext(context.Context, string, ...any) (sql.Result, error) }
func interfaceWrite(ctx context.Context, tx executor) (sql.Result, error) {
	return tx.ExecContext(ctx, "UPDATE records SET title='Revised'")
}

func inspectConnection(ctx context.Context, conn *pgconn.PgConn) {
	_ = conn.ParameterStatus("server_version")
	_ = conn.StartPipeline(ctx)
	_ = conn.Conn()
	_ = conn.Conn
}

func queueRequests(pipeline *pgconn.Pipeline) {
	pipeline.SendPrepare("probe", "SELECT 1", nil)
	pipeline.SendQueryParams("SELECT 1", nil, nil, nil, nil)
	pipeline.SendQueryPrepared("probe", nil, nil, nil)
}
`)
	frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
	if err != nil {
		t.Fatal(err)
	}
	registry := indexSQLRegistry(frozen)
	err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
		ImportPath: "github.com/AsterLabsHQ/aster-server/internal/data/planning", SQLMode: SQLOwned, Owner: "planning",
	}}, registry)
	if err == nil {
		t.Fatal("typed SQL write fixture unexpectedly passed")
	}
	for _, want := range []string{
		"cannot CopyFrom records (owner workitem, package owner planning)",
		"opaque CopyFrom table identifier",
		"cannot routine capture_cross_space_event_authorizations event_outbox",
		"opaque SQL statement",
		"opaque SQL method value ExecContext",
		"cannot update records (owner workitem, package owner planning)",
		"StartPipeline: opaque SQL execution path",
		"Conn: opaque SQL execution path",
		"opaque SQL method value Conn",
		"SendPrepare: opaque SQL execution path",
		"SendQueryParams: opaque SQL execution path",
		"SendQueryPrepared: opaque SQL execution path",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("wanted %q, got %v", want, err)
		}
	}
	if count := len(strings.Split(err.Error(), "\n")); count != 13 {
		// The routine reports both its direct write tables. The authorized method
		// expression and the connection status check must produce no diagnostics.
		t.Fatalf("got %d diagnostics, expected 13: %v", count, err)
	}
}

func TestSQLRegistryDetectsChangedEffectsWithoutCountChanges(t *testing.T) {
	frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
	if err != nil {
		t.Fatal(err)
	}
	active := frozen
	active.Functions = slices.Clone(active.Functions)
	active.ForeignKeys = slices.Clone(active.ForeignKeys)
	active.Functions[0].DefinitionSHA256 = strings.Repeat("a", 64)
	active.ForeignKeys[0].OnDelete += " changed"
	err = compareSQLInventory(frozen, active)
	if err == nil || !strings.Contains(err.Error(), "active function "+active.Functions[0].Signature) ||
		!strings.Contains(err.Error(), "active foreign key "+foreignKeyIdentity(active.ForeignKeys[0])) {
		t.Fatalf("wanted routine and foreign-key drift errors, got %v", err)
	}
}

func TestActiveWritePathRegisterEnforcesOwnershipAndDetectsDrift(t *testing.T) {
	t.Run("rejects cross-owner target package in active register", func(t *testing.T) {
		root := copyArchitectureFixture(t)
		writePackageFixture(t, root, activeWritePathsPath, `version: 1
baseline: 0fbf046dd4dd3e15ed7c62a4e078aa89d94a58f5
migrations:
  - kind: maintenance
    entry: migrate
    owner: planning
    operation: insert
    tables:
      - platform_holiday_calendars
    from_function: seedBuiltinHolidayCalendars
    from_source: internal/store/platform_holiday_calendar.go
    to_function: SeedBuiltinHolidayCalendars
    to_source: internal/data/workitem/holiday_calendar.go
`)
		err := CheckArchitecture(t.Context(), root)
		if err == nil || !strings.Contains(err.Error(), `must reside under internal/data/planning/ for owner "planning"`) {
			t.Fatalf("wanted cross-owner migration rejection, got %v", err)
		}
	})

	t.Run("rejects undocumented drift when maintenance write path is removed", func(t *testing.T) {
		root := copyArchitectureFixture(t)
		const target = "internal/data/planning/holiday_calendar.go"
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(target)))
		if err != nil {
			t.Fatal(err)
		}
		mutated := strings.Replace(string(raw), "INSERT INTO platform_holiday_calendars (region, year, revision)", "SELECT 1 --", 1)
		if mutated == string(raw) {
			t.Fatal("expected SeedBuiltinHolidayCalendars insert statement in fixture")
		}
		writePackageFixture(t, root, target, mutated)
		err = CheckArchitecture(t.Context(), root)
		if err == nil || !strings.Contains(err.Error(), "maintenance or dynamic Go SQL write paths differ from the register") {
			t.Fatalf("wanted write-path drift error, got %v", err)
		}
	})

	t.Run("rejects SQL execution inside SQLForbidden planning HTTP adapter", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/service/planning/sql_probe.go", `package planning

import (
	"context"
	"database/sql"
)

func illegalRead(ctx context.Context, db *sql.DB) *sql.Row {
	return db.QueryRowContext(ctx, "SELECT 1")
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/service/planning", SQLMode: SQLForbidden,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot execute SQL directly") {
			t.Fatalf("wanted SQLForbidden rejection for internal/service/planning, got %v", err)
		}
	})

	t.Run("rejects SQL execution inside SQLForbidden views HTTP adapter", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/service/views/sql_probe.go", `package views

import (
	"context"
	"database/sql"
)

func illegalRead(ctx context.Context, db *sql.DB) *sql.Row {
	return db.QueryRowContext(ctx, "SELECT 1")
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/service/views", SQLMode: SQLForbidden,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot execute SQL directly") {
			t.Fatalf("wanted SQLForbidden rejection for internal/service/views, got %v", err)
		}
	})

	t.Run("rejects SQL writes and opaque SQL inside SQLReadOnly views query package", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/data/query/views/write_probe.go", `package views

import (
	"context"
	"database/sql"
)

func illegalUpdate(ctx context.Context, tx *sql.Tx) (sql.Result, error) {
	return tx.ExecContext(ctx, "UPDATE project_views SET revision = revision + 1 WHERE id = $1", "v1")
}

func illegalOpaque(ctx context.Context, tx *sql.Tx, dynamic string) *sql.Row {
	return tx.QueryRowContext(ctx, dynamic)
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/data/query/views", SQLMode: SQLReadOnly,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot update owned table project_views") || !strings.Contains(err.Error(), "opaque SQL statement") {
			t.Fatalf("wanted SQLReadOnly write and opaque SQL rejection for internal/data/query/views, got %v", err)
		}
	})

	t.Run("rejects SQL execution inside SQLForbidden search HTTP adapter", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/service/search/sql_probe.go", `package search

import (
	"context"
	"database/sql"
)

func illegalRead(ctx context.Context, db *sql.DB) *sql.Row {
	return db.QueryRowContext(ctx, "SELECT 1")
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/service/search", SQLMode: SQLForbidden,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot execute SQL directly") {
			t.Fatalf("wanted SQLForbidden rejection for internal/service/search, got %v", err)
		}
	})

	t.Run("rejects SQL writes and opaque SQL inside SQLReadOnly search query package", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/data/query/search/write_probe.go", `package search

import (
	"context"
	"database/sql"
)

func illegalInsert(ctx context.Context, tx *sql.Tx) (sql.Result, error) {
	return tx.ExecContext(ctx, "INSERT INTO search_recent_items (tenant_id, member_id, object_kind, object_id) VALUES ($1, $2, $3, $4)", "t", "m", "view", "v1")
}

func illegalOpaque(ctx context.Context, tx *sql.Tx, dynamic string) *sql.Row {
	return tx.QueryRowContext(ctx, dynamic)
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/data/query/search", SQLMode: SQLReadOnly,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot insert owned table search_recent_items") || !strings.Contains(err.Error(), "opaque SQL statement") {
			t.Fatalf("wanted SQLReadOnly write and opaque SQL rejection for internal/data/query/search, got %v", err)
		}
	})

	t.Run("rejects SQL execution inside SQLForbidden schedule HTTP adapter", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/service/schedule/sql_probe.go", `package schedule

import (
	"context"
	"database/sql"
)

func illegalRead(ctx context.Context, db *sql.DB) *sql.Row {
	return db.QueryRowContext(ctx, "SELECT 1")
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/service/schedule", SQLMode: SQLForbidden,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot execute SQL directly") {
			t.Fatalf("wanted SQLForbidden rejection for internal/service/schedule, got %v", err)
		}
	})

	t.Run("rejects SQL writes and opaque SQL inside SQLReadOnly schedule query package", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/data/query/schedule/write_probe.go", `package schedule

import (
	"context"
	"database/sql"
)

func illegalUpdate(ctx context.Context, tx *sql.Tx) (sql.Result, error) {
	return tx.ExecContext(ctx, "UPDATE record_plan_revisions SET revision = revision + 1 WHERE record_id = $1", "r1")
}

func illegalOpaque(ctx context.Context, tx *sql.Tx, dynamic string) *sql.Row {
	return tx.QueryRowContext(ctx, dynamic)
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/data/query/schedule", SQLMode: SQLReadOnly,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot update owned table record_plan_revisions") || !strings.Contains(err.Error(), "opaque SQL statement") {
			t.Fatalf("wanted SQLReadOnly write and opaque SQL rejection for internal/data/query/schedule, got %v", err)
		}
	})

	t.Run("rejects SQL execution inside SQLForbidden workitemquery HTTP adapter", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/service/workitemquery/sql_probe.go", `package workitemquery

import (
	"context"
	"database/sql"
)

func illegalRead(ctx context.Context, db *sql.DB) *sql.Row {
	return db.QueryRowContext(ctx, "SELECT 1")
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/service/workitemquery", SQLMode: SQLForbidden,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot execute SQL directly") {
			t.Fatalf("wanted SQLForbidden rejection for internal/service/workitemquery, got %v", err)
		}
	})

	t.Run("rejects SQL writes and opaque SQL inside SQLReadOnly workitem query package", func(t *testing.T) {
		root := t.TempDir()
		for _, file := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			writePackageFixture(t, root, file, string(data))
		}
		writePackageFixture(t, root, "internal/data/query/workitem/write_probe.go", `package workitem

import (
	"context"
	"database/sql"
)

func illegalUpdate(ctx context.Context, tx *sql.Tx) (sql.Result, error) {
	return tx.ExecContext(ctx, "UPDATE records SET title = $1 WHERE id = $2", "x", "r1")
}

func illegalOpaque(ctx context.Context, tx *sql.Tx, dynamic string) *sql.Row {
	return tx.QueryRowContext(ctx, dynamic)
}
`)
		frozen, err := readSQLRegistry(filepath.Join("..", ".."), activeTableRegistryPath)
		if err != nil {
			t.Fatal(err)
		}
		err = checkPackageWrites(t.Context(), root, []ManagedPackage{{
			ImportPath: "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem", SQLMode: SQLReadOnly,
		}}, indexSQLRegistry(frozen))
		if err == nil || !strings.Contains(err.Error(), "cannot update owned table records") || !strings.Contains(err.Error(), "opaque SQL statement") {
			t.Fatalf("wanted SQLReadOnly write and opaque SQL rejection for internal/data/query/workitem, got %v", err)
		}
	})
}

func TestAgentSchemaOnlyAllowsRegisteredAdditions(t *testing.T) {
	table := archmap.SQLTable{Name: "agent_configs", Owner: "agent"}
	inbox := archmap.SQLTable{Name: "member_agent_notifications", Owner: "notification"}
	exports := archmap.SQLTable{Name: "record_exports", Owner: "importexport"}
	key := archmap.SQLForeignKey{Table: table.Name, Owner: table.Owner, Referenced: "tenant_members"}
	var inv archmap.SQLInventory
	add := activeSchemaRegister{AddedTables: []archmap.SQLTable{table, inbox, exports}, AddedForeignKeys: []archmap.SQLForeignKey{key}}
	if err := applyStorageSchemaDelta(&inv, add); err != nil {
		t.Fatal(err)
	}
	for name, delta := range map[string]activeSchemaRegister{
		"retire table": {RemovedTables: []archmap.SQLTable{table}},
		"retire inbox": {RemovedTables: []archmap.SQLTable{inbox}},
		"other inbox":  {AddedTables: []archmap.SQLTable{{Name: "other", Owner: "notification"}}},
		"other export": {AddedTables: []archmap.SQLTable{{Name: "other", Owner: "importexport"}}},
		"retire key":   {RemovedForeignKeys: inv.ForeignKeys},
		"wrong table":  {AddedTables: []archmap.SQLTable{{Name: "file_objects", Owner: "agent"}}},
		"wrong key":    {AddedForeignKeys: []archmap.SQLForeignKey{{Table: "file_objects", Owner: "agent"}}},
	} {
		current := inv
		if err := applyStorageSchemaDelta(&current, delta); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestFileSchemaRetirementRequiresExactOwnerAndConstraint(t *testing.T) {
	table := archmap.SQLTable{Name: "old_files", Owner: "workitem"}
	key := archmap.SQLForeignKey{Table: table.Name, Owner: table.Owner, Referenced: "records", OnDelete: "no action"}
	base := func() archmap.SQLInventory {
		return archmap.SQLInventory{Tables: []archmap.SQLTable{table}, ForeignKeys: []archmap.SQLForeignKey{key}}
	}
	inv := base()
	delta := activeSchemaRegister{RemovedTables: inv.Tables, RemovedForeignKeys: inv.ForeignKeys}
	if err := applyStorageSchemaDelta(&inv, delta); err != nil || len(inv.Tables)+len(inv.ForeignKeys) != 0 {
		t.Fatalf("exact retirement failed: %+v, %v", inv, err)
	}
	inv = base()
	inv.ForeignKeys[0].OnDelete = "cascade"
	if err := applyStorageSchemaDelta(&inv, delta); err == nil {
		t.Error("accepted an unregistered referential action")
	}
	inv = base()
	inv.Tables[0].Owner = "planning"
	if err := applyStorageSchemaDelta(&inv, activeSchemaRegister{RemovedTables: inv.Tables}); err == nil {
		t.Error("accepted retirement outside the storage owners")
	}
}

func TestSnapshotAdapterCannotIssueOtherStatements(t *testing.T) {
	root := filepath.Join("..", "..")
	registry, err := checkSQLRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	policy, ok := classifyPackage("internal/data/crossspace/snapshot")
	if !ok || policy.sql != SQLAuthorizationSnapshot {
		t.Fatalf("missing snapshot policy: %+v", policy)
	}
	for _, statement := range []string{
		"UPDATE event_outbox SET payload = NULL",
		"DELETE FROM cross_space_event_authorizations",
		"SELECT capture_cross_space_event_authorizations($1,$2,$3,$4)",
		"SELECT 1",
	} {
		effects, err := archmap.InspectRuntimeSQL(statement, registry.routines, nil)
		if err != nil {
			t.Fatal(err)
		}
		if registry.checkAuthorizationSnapshot(statement, effects) == nil {
			t.Fatalf("allowed unrelated snapshot statement %q", statement)
		}
	}
}
