package archmap

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestServiceDatabaseObjectsFromDDL(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(filepath.Join(root, ActiveSchemaPath), os.DirFS(filepath.Join("../..", ActiveSchemaPath))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ActiveBaselineSQL)
	ddl, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const extra = `
CREATE VIEW joined AS SELECT r.id FROM ((records r JOIN projects p ON true)
  JOIN users u ON true), ONLY tenants t;
CREATE VIEW scoped AS SELECT id FROM records WHERE project_scope_is_active(tenant_id, project_id);
CREATE VIEW "a.b" AS SELECT id FROM records;
CREATE VIEW public.dotted AS SELECT id FROM projects;
CREATE OR REPLACE VIEW public.dotted AS SELECT id FROM "a.b";
CREATE VIEW nested_dotted AS SELECT id FROM public.dotted;
CREATE SEQUENCE IF NOT EXISTS public.counter;
CREATE VIEW explicit_counter AS SELECT last_value FROM public.counter;
CREATE VIEW named_counter AS SELECT last_value FROM event_outbox_position_seq;
CREATE VIEW implicit_counter AS SELECT last_value FROM account_credential_audit_events_id_seq;
`
	if err := os.WriteFile(path, append(ddl, extra...), 0644); err != nil {
		t.Fatal(err)
	}
	inventory, err := InspectServiceSQLInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	views := ViewTables(inventory)
	for _, view := range []string{"explicit_counter", "named_counter", "implicit_counter"} {
		_, _, err := serviceGrants(inventory, nil, "app", RuntimeSQL{Reads: []string{view}})
		if err == nil || !strings.Contains(err.Error(), "unregistered runtime read") {
			t.Errorf("sequence read through %s: %v", view, err)
		}
	}
	for _, name := range []string{`"a.b"`, "dotted", "nested_dotted"} {
		if !slices.Equal(views[name], []string{"records"}) {
			t.Errorf("view %s reads %v, want [records]", name, views[name])
		}
	}
	for view, table := range map[string]string{
		"active_projects": "projects",
		"tenant_permission_group_effective_members": "tenant_permission_group_departments",
		"tenant_planning_team_effective_members":    "tenant_planning_team_departments",
	} {
		if !slices.Contains(views[view], table) {
			t.Errorf("%s missing %s in %v", view, table, views[view])
		}
	}
	report := ServiceCoupling{Version: 1}
	report.AddDatabaseObjects(inventory, map[string]string{
		"records": "workitem", "users": "identity", "tenants": "identity", "projects": "project", "spaces": "project",
	})
	var buf bytes.Buffer
	if err := report.Write(&buf); err != nil {
		t.Fatal(err)
	}
	err = CheckServiceCoupling([]byte("version: 1\n"), buf.Bytes())
	for _, want := range []string{
		"database view joined (identity, project, workitem) -> projects, records, tenants, users",
		"database view scoped (project, workitem) -> projects, records, spaces",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing diagnostic %q in %v", want, err)
		}
	}
}

func TestViewFunctionCycle(t *testing.T) {
	views := ViewTables(SQLInventory{
		Views:     []SQLView{{Name: "scope", Reads: []string{"records"}, Calls: []string{"scope"}}},
		Functions: []SQLFunction{{Name: "scope", Reads: []string{"scope", "users"}}},
	})
	if !slices.Equal(views["scope"], []string{"records", "users"}) {
		t.Fatalf("incomplete closure %v", views)
	}
}

func TestServiceFunctionReadSources(t *testing.T) {
	const sql = `CREATE FUNCTION lookup() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  PERFORM 1 FROM (records JOIN projects ON true), ONLY users;
  EXECUTE 'SELECT 1 FROM spaces, LATERAL (TABLE tenants) t';
END
$$`
	tokens, err := tokenizeSQL(sql, 1)
	if err != nil {
		t.Fatal(err)
	}
	fn, err := inspectSQLFunction(sqlDefinition{name: "lookup", file: "fixture.sql", tokens: tokens, start: 3},
		"workitem", map[string]bool{"records": true, "projects": true, "users": true, "spaces": true, "tenants": true}, nil, serviceSQLReads)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fn.Reads, []string{"projects", "records", "spaces", "tenants", "users"}) {
		t.Fatalf("incomplete SQL function reads %v", fn.Reads)
	}
}

func TestDatabaseObjectClosure(t *testing.T) {
	owners := map[string]string{
		"records": "workitem", "users": "identity", "projects": "project", "outbox": PerServiceInfra,
	}
	inventory := SQLInventory{
		Views: []SQLView{
			{Name: "members", Reads: []string{"users", "projects"}},
			{Name: "nested", Reads: []string{"members"}},
		},
		Functions: []SQLFunction{
			{Name: "first", Reads: []string{"nested"}, Calls: []string{"second"}},
			{Name: "second", Writes: []SQLWrite{{Table: "public.records"}}, Calls: []string{"first"}},
			{Name: "local", Reads: []string{"records", "outbox"}},
		},
		Triggers: []SQLTrigger{
			{Name: "users_stamp", Function: "stamp", Table: "users"},
			{Name: "records_stamp", Function: "stamp", Table: "records"},
			{Name: "local_stamp", Function: "local", Table: "records"},
		},
	}
	var report ServiceCoupling
	report.AddDatabaseObjects(inventory, owners)
	want := []databaseObject{
		{"members", "view", []string{"identity", "project"}, []string{"projects", "users"}},
		{"nested", "view", []string{"identity", "project"}, []string{"projects", "users"}},
		{"first", "function", []string{"identity", "project", "workitem"}, []string{"projects", "records", "users"}},
		{"second", "function", []string{"identity", "project", "workitem"}, []string{"projects", "records", "users"}},
		{"stamp", "trigger", []string{"identity", "workitem"}, []string{"records", "users"}},
	}
	if !reflect.DeepEqual(report.DatabaseObjects, want) {
		t.Fatalf("got %+v, want %+v", report.DatabaseObjects, want)
	}
}

func TestDuplicateAssemblyAddsServiceCoupling(t *testing.T) {
	const entry = "    - {function: compose, owner: workitem, collaborators: [project]}\n"
	const current = "transaction_collaborators:\n  assemblies:\n" + entry
	err := CheckServiceCoupling([]byte(current), []byte(current+entry))
	const want = "new service coupling:\n- transaction collaborator workitem -> project (compose)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestNewTransactionAndFunctionCoupling(t *testing.T) {
	const sql = "CREATE FUNCTION lookup() RETURNS int LANGUAGE sql AS $$ SELECT 1 FROM users JOIN records ON true $$"
	tokens, err := tokenizeSQL(sql, 1)
	if err != nil {
		t.Fatal(err)
	}
	fn, err := inspectSQLFunction(sqlDefinition{name: "lookup", file: "fixture.sql", tokens: tokens, start: 3},
		"workitem", map[string]bool{"users": true, "records": true}, nil, serviceSQLReads)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(report ServiceCoupling) []byte {
		t.Helper()
		var buf bytes.Buffer
		if err := report.Write(&buf); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	report := ServiceCoupling{Version: 1}
	report.TransactionCollaborators.Assemblies = []ServiceAssembly{{"compose", "workitem", []string{"project"}}}
	current := encode(report)
	report.TransactionCollaborators.Assemblies = []ServiceAssembly{
		{"compose", "workitem", []string{"planning", "project"}},
		{"helper", "workitem", []string{"planning"}},
	}
	report.AddDatabaseObjects(SQLInventory{Functions: []SQLFunction{fn}}, map[string]string{"users": "identity", "records": "workitem"})
	next := encode(report)
	err = CheckServiceCoupling(current, next)
	for _, want := range []string{"transaction collaborator workitem -> planning (compose, helper)", "database function lookup (identity, workitem) -> records, users"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want %q", err, want)
		}
	}
	report.DatabaseObjects[0].Tables = append(report.DatabaseObjects[0].Tables, "roles")
	wider := encode(report)
	if err := CheckServiceCoupling(next, wider); err == nil || !strings.Contains(err.Error(), "database function lookup") {
		t.Fatalf("expected added function dependency, got %v", err)
	}
	for _, reduced := range [][]byte{next, current} {
		if err := CheckServiceCoupling(wider, reduced); err == nil || !strings.Contains(err.Error(), "regenerate") || strings.Contains(err.Error(), "new service coupling") {
			t.Fatalf("expected only a refresh for removed coupling, got %v", err)
		}
	}
}
