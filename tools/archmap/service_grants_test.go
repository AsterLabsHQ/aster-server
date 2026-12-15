package archmap

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestServiceGrants(t *testing.T) {
	inventory := SQLInventory{
		writePolicy: map[string]string{"audit": "", "outbox": "captured"},
		Views:       []SQLView{{Name: "active", Reads: []string{"members"}}},
		Functions: []SQLFunction{
			{Name: "changed", Calls: []string{"check_group"}, Writes: []SQLWrite{{Table: "events", Operation: "insert"}}},
			{Name: "check_group", Signature: "check_group(ids text [ ] , now timestamp with time zone)", Reads: []string{"groups"}},
			{Name: "unused", Signature: "unused()"},
		},
		Triggers: []SQLTrigger{{Table: "items", Function: "changed", Events: "after update"}},
	}
	owners := map[string]string{
		"items": "item", "audit": "item", "members": "identity", "groups": "identity", "users": "identity", "tenants": "identity",
		"events": PerServiceInfra, "outbox": PerServiceInfra, "leases": PerServiceInfra,
	}
	direct := RuntimeSQL{Reads: []string{"active"}, Locks: []string{"users"}, Writes: []SQLWrite{{Operation: "update", Table: "outbox"}}}
	got, err := serviceGrants(inventory, owners, "item", direct)
	want := map[string]string{
		"runtime_schema_status": "s", "items": "siud", "audit": "si", "active": "s", "members": "s", "groups": "s", "users": "sl",
		"events": "i", "outbox": "su", "check_group(text[], timestamp with time zone)": "x",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}
	if _, err := serviceGrants(inventory, owners, "identity", RuntimeSQL{Locks: []string{"audit"}}); err == nil {
		t.Fatal("row lock must not override append-only policy")
	}
}

func TestServiceGrantsCheck(t *testing.T) {
	generate := func(effects RuntimeSQL) []byte {
		t.Helper()
		var b GrantReports
		var tasks map[string]ExceptionTasks
		if len(effects.Locks) > 0 {
			tasks = map[string]ExceptionTasks{"item": {Writes: map[string]string{"other": "C1"}, Locks: map[string]string{"other": "L2"}}}
		}
		owners := map[string]string{"one": "other", "two": "other"}
		if err := WriteServiceGrants(&b, SQLInventory{}, owners, map[string]RuntimeSQL{"item": effects}, tasks); err != nil {
			t.Fatal(err)
		}
		return b.SQL.Bytes()
	}
	old := generate(RuntimeSQL{Reads: []string{"one"}})
	next := generate(RuntimeSQL{Locks: []string{"two"}, Writes: []SQLWrite{{Operation: "insert", Table: "two"}}})
	if err := CheckServiceGrants(bytes.ReplaceAll(old, []byte("\n"), []byte("\r\n")), old); err != nil {
		t.Fatal(err)
	}
	err := CheckServiceGrants(old, next)
	for _, want := range []string{"SELECT two", "INSERT two", "ROW LOCK two"} {
		if err == nil || !strings.Contains(err.Error(), "aster_item_runtime "+want) {
			t.Errorf("missing %s: %v", want, err)
		}
	}
	if err := CheckServiceGrants(old, generate(RuntimeSQL{})); err == nil || !strings.Contains(err.Error(), "reduced") {
		t.Fatalf("withdrawal: %v", err)
	}
}

func TestRuntimeWritePolicy(t *testing.T) {
	inventory, err := InspectServiceSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	if column, ok := inventory.writePolicy["audit_events"]; !ok || column != "" || inventory.writePolicy["event_outbox"] != "cross_space_authorizations_captured" {
		t.Fatalf("unexpected write policy: %v", inventory.writePolicy)
	}
}

func TestGrantTasksExplainOnlyObservedOperations(t *testing.T) {
	owners := map[string]string{"audit": "other"}
	tasks := map[string]ExceptionTasks{"item": {Writes: map[string]string{"other": "C1"}}}
	for _, tc := range []struct{ sql, want string }{
		{"INSERT INTO audit VALUES (1)", "i"},
		{"INSERT INTO audit VALUES (1) RETURNING id", "si"},
		{"INSERT INTO audit VALUES (1) ON CONFLICT (id) DO NOTHING", "si"},
		{"INSERT INTO audit VALUES (1) ON CONFLICT (id) DO UPDATE SET id=excluded.id", "siu"},
	} {
		effects, err := InspectRuntimeSQL(tc.sql, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		direct := map[string]RuntimeSQL{"item": effects}
		var reports GrantReports
		if err := WriteServiceGrants(&reports, SQLInventory{}, owners, direct, tasks); err != nil || !strings.Contains(reports.SQL.String(), "'audit', 'other', '"+tc.want+"', 'C1'") {
			t.Fatalf("%s: %v, %s", tc.sql, err, reports.SQL.String())
		}
		if err := WriteServiceGrants(&GrantReports{}, SQLInventory{}, owners, direct, nil); err == nil {
			t.Fatal("accepted unregistered write")
		}
	}
	if err := WriteServiceGrants(&GrantReports{}, SQLInventory{}, owners, map[string]RuntimeSQL{"item": {}}, tasks); err == nil {
		t.Fatal("task without an access path")
	}
}
