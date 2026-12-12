package archguard

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/tools/archmap"
)

func TestArchitectureRejectsCrossOwnerSQL(t *testing.T) {
	root := fixtureModuleRoot(t, "ones.local/backend")
	// Exercise discovery, dependency classification and typed SQL together
	// with the real predicate builders and the repository's verified owners.
	const authz = "internal/kernel/authzsql"
	if err := os.CopyFS(filepath.Join(root, authz), os.DirFS(filepath.Join("../../..", authz))); err != nil {
		t.Fatal(err)
	}
	registry, err := checkSQLRegistry("../../..")
	if err != nil {
		t.Fatal(err)
	}
	const path = "internal/domain/planning/writes.go"
	writePackageFixture(t, root, path, `package planning

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/kernel/authzsql"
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
	const readPath = "internal/app/query/workitems/query.go"
	writePackageFixture(t, root, readPath, `package workitems

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/kernel/authzsql"
)

func visible(ctx context.Context, tx *sql.Tx) *sql.Row {
	predicate := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(1), authzsql.Param(2), authzsql.Active)
	statement := ("SELECT r.id FROM records r WHERE " + predicate) + " LIMIT 1"
	return tx.QueryRowContext(ctx, statement, "member", false)
}
`)
	managed, err := fixtureDependencies(t, root)
	if err != nil {
		t.Fatal(err)
	}
	check := func(wants ...string) {
		t.Helper()
		sites, err := scanSQLPackages(t.Context(), root, managed, registry)
		if len(wants) == 0 {
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(sites, []string{path + " insert planning QueryRowContext"}) {
				t.Fatalf("expected only the authorized owner write, got %v", sites)
			}
			return
		}
		for _, want := range wants {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("wanted architecture error %q, got %v", want, err)
			}
		}
		if strings.Contains(err.Error(), "internal/app/query/workitems/query.go:") {
			t.Fatalf("typed authorization expression failed the read-only check: %v", err)
		}
	}
	check(
		"QueryRowContext: table write ownership violation: ones.local/backend/internal/domain/planning cannot insert tenants",
		"ExecContext: table write ownership violation: ones.local/backend/internal/domain/planning cannot update records",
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
}

func TestSchemaSQLGuardAcceptsOnlyRegisteredExecutionSites(t *testing.T) {
	repo := filepath.Join("..", "..", "..")
	registry, err := checkSQLRegistry(repo)
	if err != nil {
		t.Fatal(err)
	}
	root := fixtureModuleRoot(t, "ones.local/backend")
	packagePath := filepath.FromSlash(archmap.ActiveSchemaPath)
	if err := os.CopyFS(filepath.Join(root, packagePath), os.DirFS(filepath.Join(repo, packagePath))); err != nil {
		t.Fatal(err)
	}
	managed := []ManagedPackage{{ImportPath: schemaImport, SQLMode: SQLOwned, Owner: "platform"}}
	if _, err := scanSQLPackages(t.Context(), root, managed, registry); err != nil {
		t.Fatalf("registered schema SQL should pass: %v", err)
	}

	writePackageFixture(t, root, archmap.ActiveSchemaPath+"/extra.go", `package schema

import (
	"context"
	"database/sql"
)

func assignBaseline() { baselineSQL = "SELECT 1" }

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
	if _, err := scanSQLPackages(t.Context(), root, managed, registry); err == nil {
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

func TestSQLGateRecognizesTypedDatabaseEntrypointsAndOpaqueTargets(t *testing.T) {
	root := fixtureModuleRoot(t, "ones.local/backend")
	const path = "internal/domain/planning/probes.go"
	const probes = `package planning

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
`
	writePackageFixture(t, root, path, probes)
	frozen, err := readSQLRegistry(filepath.Join("..", "..", ".."), activeTableRegistryPath)
	if err != nil {
		t.Fatal(err)
	}
	registry := indexSQLRegistry(frozen)
	_, err = scanSQLPackages(t.Context(), root, []ManagedPackage{{
		ImportPath: "ones.local/backend/internal/domain/planning", SQLMode: SQLOwned, Owner: "planning",
	}}, registry)
	if err == nil {
		t.Fatal("typed SQL write fixture unexpectedly passed")
	}
	// Keep each joined error intact so both indirect writes are attributed
	// to the routine call, regardless of their ordering or line count.
	diagnostics := map[string]string{}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("expected SQL site diagnostics, got %v", err)
	}
	for _, issue := range joined.Unwrap() {
		location, detail, found := strings.Cut(issue.Error(), ": ")
		if !found {
			t.Fatal(issue)
		}
		diagnostics[location] += detail
	}
	for source, wants := range map[string][]string{
		"(*sql.Tx).QueryRowContext":    nil,
		"conn.ParameterStatus":         nil,
		"CopyFrom(ctx, pgx.Identifier": {"cannot CopyFrom records (owner workitem, package owner planning)"},
		"CopyFrom(ctx, target":         {"opaque CopyFrom table identifier"},
		"SELECT capture_cross_space_event_authorizations": {
			"cannot routine capture_cross_space_event_authorizations event_outbox",
			"cannot routine capture_cross_space_event_authorizations cross_space_event_authorizations",
		},
		"tx.ExecContext(ctx, statement)": {"opaque SQL statement"},
		"execute := tx.ExecContext":      {"opaque SQL method value ExecContext"},
		"UPDATE records SET":             {"cannot update records (owner workitem, package owner planning)"},
		"conn.StartPipeline":             {"StartPipeline: opaque SQL execution path"},
		"conn.Conn()":                    {"Conn: opaque SQL execution path"},
		"conn.Conn\n":                    {"opaque SQL method value Conn"},
		"pipeline.SendPrepare":           {"SendPrepare: opaque SQL execution path"},
		"pipeline.SendQueryParams":       {"SendQueryParams: opaque SQL execution path"},
		"pipeline.SendQueryPrepared":     {"SendQueryPrepared: opaque SQL execution path"},
	} {
		if strings.Count(probes, source) != 1 {
			t.Fatalf("ambiguous or missing fixture %q", source)
		}
		before, _, _ := strings.Cut(probes, source)
		location := fmt.Sprintf("%s:%d", path, strings.Count(before, "\n")+1)
		got := diagnostics[location]
		if len(wants) == 0 && got != "" {
			t.Errorf("%s: unexpected %s", location, got)
		}
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("%s: wanted %q, got %q", location, want, got)
			}
		}
		delete(diagnostics, location)
	}
	if len(diagnostics) != 0 {
		t.Errorf("unexpected diagnostics: %v", diagnostics)
	}
}

func TestSQLRegistryDetectsChangedEffectsWithoutCountChanges(t *testing.T) {
	frozen, err := readSQLRegistry(filepath.Join("..", "..", ".."), activeTableRegistryPath)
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
	// Only these source trees and registers participate in active inventory
	// validation. Restore each mutation before the next subtest.
	root := t.TempDir()
	for _, dir := range []string{archmap.ActiveSchemaPath, "internal/domain", "internal/kernel/events"} {
		if err := os.CopyFS(filepath.Join(root, dir), os.DirFS(filepath.Join("../../..", dir))); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{tableRegistryPath, activeTableRegistryPath, activeWritePathsPath} {
		body, err := os.ReadFile(filepath.Join("../../..", path))
		if err != nil {
			t.Fatal(err)
		}
		writePackageFixture(t, root, path, string(body))
	}
	if _, err := checkSQLRegistry(root); err != nil {
		t.Fatalf("unchanged registry fixture: %v", err)
	}
	checkDrift := func(t *testing.T, path, before, after string, wants ...string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		mutated := after
		if before != "" {
			mutated = strings.Replace(string(raw), before, after, 1)
		}
		if mutated == string(raw) {
			t.Fatalf("missing mutation in %s", path)
		}
		t.Cleanup(func() { writePackageFixture(t, root, path, string(raw)) })
		writePackageFixture(t, root, path, mutated)
		_, err = checkSQLRegistry(root)
		for _, want := range wants {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("expected %q, got %v", want, err)
			}
		}
	}
	t.Run("rejects trigger and schema digest drift", func(t *testing.T) {
		checkDrift(t, archmap.ActiveBaselineSQL,
			"records_sync_field_clocks AFTER INSERT OR UPDATE OF attributes ON records",
			"records_sync_field_clocks BEFORE INSERT OR UPDATE OF attributes ON records",
			"active "+archmap.ActiveBaselineSQL+" differs from the registered schema digest",
			"active trigger records.records_sync_field_clocks differs from the register")
	})
	t.Run("rejects cross-owner target package in active register", func(t *testing.T) {
		checkDrift(t, activeWritePathsPath, "", `version: 1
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
    to_source: internal/domain/workitem/holiday_calendar.go
`, `must reside under internal/domain/planning/ for owner "planning"`)
	})
	t.Run("rejects undocumented drift when maintenance write path is removed", func(t *testing.T) {
		checkDrift(t, "internal/domain/planning/holiday_calendar.go",
			"INSERT INTO platform_holiday_calendars (region, year, revision)", "SELECT 1 --",
			"maintenance or dynamic Go SQL write paths differ from the register")
	})
}

func TestSQLAdapterAndQueryPolicies(t *testing.T) {
	root := fixtureModuleRoot(t, "ones.local/backend")
	const header = `package %s
import ("context"; "database/sql")
`
	const read = `func illegalRead(ctx context.Context, db *sql.DB) *sql.Row {
	return db.QueryRowContext(ctx, "SELECT 1")
}
`
	const query = `func illegalWrite(ctx context.Context, tx *sql.Tx) (sql.Result, error) {
	return tx.ExecContext(ctx, %s)
}
func illegalOpaque(ctx context.Context, tx *sql.Tx, dynamic string) *sql.Row {
	return tx.QueryRowContext(ctx, dynamic)
}
`
	expected := make(map[string][]string)
	for _, name := range []string{"planning", "views", "search", "schedule", "workitemquery"} {
		path := "internal/api/" + name + "/sql_probe.go"
		writePackageFixture(t, root, path, fmt.Sprintf(header, name)+read)
		expected[path] = []string{"cannot execute SQL directly"}
	}
	for _, tc := range []struct{ name, args, diagnostic string }{
		{"views", `"UPDATE project_views SET revision = revision + 1 WHERE id = $1", "v1"`, "cannot update owned table project_views"},
		{"search", `"INSERT INTO search_recent_items (tenant_id, member_id, object_kind, object_id) VALUES ($1, $2, $3, $4)", "t", "m", "view", "v1"`, "cannot insert owned table search_recent_items"},
		{"schedule", `"UPDATE record_plan_revisions SET revision = revision + 1 WHERE record_id = $1", "r1"`, "cannot update owned table record_plan_revisions"},
		{"workitem", `"UPDATE records SET title = $1 WHERE id = $2", "x", "r1"`, "cannot update owned table records"},
	} {
		path := "internal/app/query/" + tc.name + "/write_probe.go"
		writePackageFixture(t, root, path, fmt.Sprintf(header+query, tc.name, tc.args))
		expected[path] = []string{tc.diagnostic, "opaque SQL statement"}
	}
	managed, err := fixtureDependencies(t, root)
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := readSQLRegistry("../../..", activeTableRegistryPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = scanSQLPackages(t.Context(), root, managed, indexSQLRegistry(frozen))
	if err == nil {
		t.Fatal("invalid SQL passed the gate")
	}
	byFile := map[string]string{}
	for _, line := range strings.Split(err.Error(), "\n") {
		file, _, _ := strings.Cut(line, ":")
		if _, ok := expected[file]; !ok {
			t.Fatalf("unexpected diagnostic: %s", line)
		}
		byFile[file] += line + "\n"
	}
	for path, diagnostics := range expected {
		t.Run(path, func(t *testing.T) {
			for _, want := range diagnostics {
				if !strings.Contains(byFile[path], want) {
					t.Errorf("expected %q, got %q", want, byFile[path])
				}
			}
		})
	}
}

func TestAgentSchemaOnlyAllowsRegisteredAdditions(t *testing.T) {
	table := archmap.SQLTable{Name: "agent_configs", Owner: "agent"}
	inbox := archmap.SQLTable{Name: "member_agent_notifications", Owner: "notification"}
	key := archmap.SQLForeignKey{Table: table.Name, Owner: table.Owner, Referenced: "tenant_members"}
	var inv archmap.SQLInventory
	add := activeSchemaRegister{AddedTables: []archmap.SQLTable{table, inbox}, AddedForeignKeys: []archmap.SQLForeignKey{key}}
	if err := applyStorageSchemaDelta(&inv, add); err != nil {
		t.Fatal(err)
	}
	for name, delta := range map[string]activeSchemaRegister{
		"retire table": {RemovedTables: []archmap.SQLTable{table}},
		"retire inbox": {RemovedTables: []archmap.SQLTable{inbox}},
		"other inbox":  {AddedTables: []archmap.SQLTable{{Name: "other", Owner: "notification"}}},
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
