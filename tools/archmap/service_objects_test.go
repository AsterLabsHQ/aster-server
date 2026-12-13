package archmap

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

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

func TestNewTransactionAndFunctionCoupling(t *testing.T) {
	const sql = "CREATE FUNCTION lookup() RETURNS int LANGUAGE sql AS $$ SELECT 1 FROM users JOIN records ON true $$"
	tokens, err := tokenizeSQL(sql, 1)
	if err != nil {
		t.Fatal(err)
	}
	fn, err := inspectSQLFunction(sqlDefinition{name: "lookup", file: "fixture.sql", tokens: tokens, start: 3},
		"workitem", map[string]bool{"users": true, "records": true}, nil)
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
