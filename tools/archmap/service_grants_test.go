package archmap

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestRelayGrants(t *testing.T) {
	manifest, err := os.ReadFile("../../" + ServiceGrantsFile)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for line := range strings.Lines(string(manifest)) {
		row := strings.TrimSuffix(strings.TrimSpace(line), ",")
		if strings.HasPrefix(row, "('aster_relay_runtime',") {
			got = append(got, row)
		}
	}
	want := []string{
		"('aster_relay_runtime', 'message_outbox', 'per_service_infra', 's', '', NULL)",
		"('aster_relay_runtime', 'message_quarantine', 'per_service_infra', 's', '', NULL)",
		"('aster_relay_runtime', 'message_relay_queue', 'per_service_infra', 'sul', '', NULL)",
		"('aster_relay_runtime', 'runtime_schema_status', '', 's', '', NULL)",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("unexpected relay grants: %v", got)
	}
	shared, err := os.ReadFile("../../" + ActiveSchemaPath + "/desired.sql")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(shared, []byte("'message_quarantine'")) {
		t.Error("aster_runtime must not have access to message_quarantine")
	}
}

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
	direct := RuntimeSQL{Reads: []string{"active"}, Locks: []string{"users", "leases"}, Writes: []SQLWrite{{Operation: "update", Table: "outbox"}}}
	got, _, err := serviceGrants(inventory, owners, "item", direct)
	want := map[string]string{
		"runtime_schema_status": "s", "items": "siud", "audit": "si", "active": "s", "members": "s", "groups": "s", "users": "sl",
		"events": "i", "outbox": "su", "leases": "sul", "check_group(text[], timestamp with time zone)": "x",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}
	if _, _, err := serviceGrants(inventory, owners, "identity", RuntimeSQL{Locks: []string{"audit"}}); err == nil {
		t.Fatal("row lock must not override append-only policy")
	}
}

func TestServiceGrantsCheck(t *testing.T) {
	generate := func(effects RuntimeSQL) []byte {
		t.Helper()
		var b GrantReports
		var tasks map[string]ExceptionTasks
		var inventory SQLInventory
		if len(effects.Locks) > 0 {
			inventory.LockColumns = map[string]string{"two": "runtime_lock"}
			inventory.Tables = []SQLTable{{Name: "two"}}
			inventory.lockTables = map[string][]sqlDefinition{"two": {lockDefinition(t, "CREATE TABLE two ("+lockColumnDDL+")")}}
			tasks = map[string]ExceptionTasks{"item": {Writes: map[string]string{"other": "C1"}, Locks: map[string]string{"other": "L2"}}}
		}
		owners := map[string]string{"one": "other", "two": "other"}
		if err := WriteServiceGrants(&b, inventory, owners, map[string]RuntimeSQL{"item": effects}, tasks); err != nil {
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

func TestServiceGrantStatements(t *testing.T) {
	const allowed = `-- ALTER TABLE users
CREATE OR REPLACE VIEW grants AS VALUES ('DROP TABLE t;', $body$ALTER TABLE$body$);
GRANT SELECT ON TABLE t TO r;
REVOKE ALL ON TABLE t FROM r;
INSERT INTO t VALUES (1);`
	if err := validateServiceGrantsSQL([]byte(allowed)); err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		"AlTeR /* nested /* comment */ */ TABLE users ADD COLUMN " + lockColumnDDL,
		"CREATE TABLE users(id int)",
		"CREATE UNLOGGED TABLE t(id int)",
		"DROP TABLE users",
		"CREATE UNIQUE INDEX idx ON users(runtime_lock)",
		"DO $$BEGIN ALTER TABLE users DROP COLUMN runtime_lock; END$$",
		"SELECT 1 INTO t",
	} {
		var b GrantReports
		b.SQL.WriteString(allowed + "\n" + ddl + ";\n")
		if err := WriteServiceGrants(&b, SQLInventory{}, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "table DDL") {
			t.Errorf("generated script with %q: %v", ddl, err)
		}
	}
}

func TestRuntimeGrantsExcludeInternalTables(t *testing.T) {
	shared := sharedGrants()
	for _, table := range []string{"schema_migrations", "runtime_grant_checksums"} {
		if _, ok := shared[table]; ok {
			t.Errorf("shared login has access to %s", table)
		}
		owners := map[string]string{table: PerServiceInfra}
		for _, access := range []RuntimeSQL{
			{Reads: []string{table}},
			{Locks: []string{table}},
			{Writes: []SQLWrite{{Table: table, Operation: "insert"}}},
		} {
			if _, _, err := serviceGrants(SQLInventory{}, owners, "item", access); err == nil || !strings.Contains(err.Error(), "internal table "+table) {
				t.Errorf("service access to %s: %v", table, err)
			}
		}
	}
}

func TestSharedGrantObjects(t *testing.T) {
	inventory, err := InspectSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Tables) == 0 {
		t.Fatal("no tables in the inventory")
	}
	excluded := map[string]bool{
		"schema_migrations": true, "runtime_grant_checksums": true, "message_quarantine": true,
		"message_inbox": true, "message_inbox_streams": true, "message_offsets": true,
	}
	shared := sharedGrants()
	for _, table := range inventory.Tables {
		if _, granted := shared[table.Name]; granted == excluded[table.Name] {
			t.Errorf("table %s: granted %v, excluded %v", table.Name, granted, excluded[table.Name])
		}
	}
	require := func(name, permission string) {
		t.Helper()
		if shared[name] != permission {
			t.Errorf("shared grant on %s = %q, want %q", name, shared[name], permission)
		}
	}
	for _, view := range inventory.Views {
		require(view.Name, "s")
	}
	for _, view := range []string{"runtime_schema_status", "runtime_service_grants", "runtime_object_privileges"} {
		require(view, "s")
	}
	// The PUBLIC revocations carry the PostgreSQL argument types of each
	// overload. IDENTITY declarations with explicit sequence names need USAGE.
	ddl, err := os.ReadFile("../../" + ActiveBaselineSQL)
	if err != nil {
		t.Fatal(err)
	}
	routines := 0
	for line := range strings.Lines(string(ddl)) {
		line = strings.TrimSpace(line)
		if sig, ok := strings.CutPrefix(line, "REVOKE EXECUTE ON FUNCTION "); ok {
			require(strings.TrimSuffix(sig, " FROM PUBLIC;"), "x")
			routines++
		}
		if name, ok := strings.CutPrefix(line, "SEQUENCE NAME "); ok {
			require(name, "USAGE")
		}
	}
	if routines != len(inventory.Functions) {
		t.Errorf("%d routine revocations for %d functions", routines, len(inventory.Functions))
	}
	require("account_credential_audit_events_id_seq", "USAGE")
	manifest, err := os.ReadFile("../../" + ServiceGrantsFile)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(manifest)) {
		if !strings.HasPrefix(line, "    ('") {
			continue
		}
		row := strings.Split(strings.TrimPrefix(line, "    ('"), "', '")
		if len(row) < 5 {
			t.Fatalf("invalid service grant row: %s", line)
		}
		if row[0] == "aster_relay_runtime" && row[1] == "message_quarantine" {
			continue
		}
		if shared[row[1]] == "" {
			t.Errorf("%s uses %s outside the shared inventory", row[0], row[1])
		}
	}
}

func TestRuntimeWritePolicy(t *testing.T) {
	inventory, err := InspectSQLInventory("../..")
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

func TestServiceGrantChecksums(t *testing.T) {
	generate := func(task, owner string, changed bool) map[string]string {
		t.Helper()
		var b GrantReports
		direct := map[string]RuntimeSQL{
			"project":  {Writes: []SQLWrite{{Table: "jobs", Operation: "insert"}}},
			"planning": {Reads: []string{"jobs"}},
		}
		if changed {
			direct["project"] = RuntimeSQL{Writes: []SQLWrite{{Table: "jobs", Operation: "update"}}}
		}
		tasks := map[string]ExceptionTasks{"project": {Writes: map[string]string{owner: task}}}
		if err := WriteServiceGrants(&b, SQLInventory{}, map[string]string{"jobs": owner}, direct, tasks); err != nil {
			t.Fatal(err)
		}
		var result map[string]string
		parts := strings.Split(b.SQL.String(), "$checksums$")
		if len(parts) != 3 || json.Unmarshal([]byte(parts[1]), &result) != nil || len(result) != 3 || len(result["aster_runtime"]) != 64 {
			t.Fatalf("bad role checksums: %s", b.SQL.String())
		}
		return result
	}
	old := generate("C1", "one", false)
	for _, docs := range []map[string]string{generate("D5", "one", false), generate("C1", "two", false)} {
		if !reflect.DeepEqual(old, docs) {
			t.Fatalf("metadata changed the runtime contract: %v vs %v", old, docs)
		}
	}
	next := generate("D5", "two", true)
	for _, pair := range [][2]map[string]string{{old, next}, {next, old}} {
		binary, installed := pair[0], pair[1]
		for role, want := range map[string]bool{"aster_project_runtime": false, "aster_planning_runtime": true} {
			if binary[role] == "" || (binary[role] == installed[role]) != want {
				t.Errorf("role %s: binary %v installed %v, want same checksum=%t", role, binary, installed, want)
			}
		}
	}
}

func TestTableExceptionOverrides(t *testing.T) {
	const table = "cross_space_event_authorizations"
	inventory := SQLInventory{Functions: []SQLFunction{{Name: "capture_cross_space_event_authorizations", Signature: "capture_cross_space_event_authorizations()", Writes: []SQLWrite{{Table: table, Operation: "insert"}}}}}
	owners := map[string]string{table: "workitem", "records": "workitem"}
	direct := map[string]RuntimeSQL{"project": {Routines: []string{"capture_cross_space_event_authorizations"}, Writes: []SQLWrite{{Table: "records", Operation: "update"}}, Locks: []string{"records"}}}
	overrides := map[string]string{table: "D5"}
	tasks := map[string]ExceptionTasks{"project": {Writes: map[string]string{"workitem": "C2"}, WriteTables: overrides, LockTables: map[string]string{"records": "L3"}}}
	var b GrantReports
	if err := WriteServiceGrants(&b, inventory, owners, direct, tasks); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.SQL.String(), "'cross_space_event_authorizations', 'workitem', 'i', 'D5'") ||
		!strings.Contains(b.SQL.String(), "'records', 'workitem', 'sul', 'C2 L3'") ||
		!strings.Contains(b.Exceptions.String(), "SQL capture_cross_space_event_authorizations") {
		t.Fatalf("wrong task or source: %s", b.Exceptions.String())
	}
	overrides["unused"] = "C1"
	if err := WriteServiceGrants(&GrantReports{}, inventory, owners, direct, tasks); err == nil || !strings.Contains(err.Error(), "unused") {
		t.Fatalf("stale override: %v", err)
	}
}

func TestExplicitSequencePrivileges(t *testing.T) {
	for _, query := range []string{
		`SELECT nextval('ids')`, `SELECT pg_catalog."setval"('ids', 1)`, `INSERT INTO jobs VALUES (pg_catalog.nextval($1))`,
		`SELECT currval('ids')`, `SELECT pg_catalog."lastval"()`,
	} {
		effects, err := InspectRuntimeSQL(query, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteServiceGrants(&GrantReports{}, SQLInventory{}, map[string]string{"jobs": "app"}, map[string]RuntimeSQL{"app": effects}, nil); err == nil || !strings.Contains(err.Error(), "manual registration of sequence privileges") {
			t.Errorf("%s: %v", query, err)
		}
	}
	plain, err := InspectRuntimeSQL(`INSERT INTO jobs (name) VALUES ('nextval(') /* setval() */ RETURNING id`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteServiceGrants(&GrantReports{}, SQLInventory{}, map[string]string{"jobs": "app"}, map[string]RuntimeSQL{"app": plain}, nil); err != nil {
		t.Fatalf("implicit identity: %v", err)
	}
}

func TestSequenceRelationPrivileges(t *testing.T) {
	owners := map[string]string{"jobs": "other", "registered_seq": "other"}
	for _, tc := range []struct {
		query  string
		reject bool
	}{
		{`SELECT last_value FROM public.jobs_id_seq`, true},
		{`SELECT * FROM jobs JOIN "counter" ON true`, true},
		{`WITH ids AS (SELECT * FROM ids) SELECT * FROM ids`, true},
		{`WITH ids AS (SELECT * FROM jobs) SELECT * FROM public.ids`, true},
		{`SELECT * FROM (WITH ids AS (SELECT * FROM jobs) SELECT * FROM ids) sub, ids`, true},
		{`WITH ids AS (SELECT * FROM jobs) SELECT * FROM ids`, false},
		{`SELECT * FROM registered_seq`, false},
		{`SELECT * FROM pg_catalog.pg_timezone_names`, false},
		{`SELECT * FROM public.pg_timezone_names`, true},
	} {
		effects, err := InspectRuntimeSQL(tc.query, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = serviceGrants(SQLInventory{}, owners, "app", effects)
		if (err != nil) != tc.reject || err != nil && !strings.Contains(err.Error(), "unregistered runtime read") {
			t.Errorf("%s: reject=%t, got %v", tc.query, tc.reject, err)
		}
	}
}

func TestTriggerWhenPrivileges(t *testing.T) {
	tokens, err := tokenizeSQL(`CREATE TRIGGER remove BEFORE DELETE ON jobs FOR EACH ROW
		WHEN (enabled(public.lookup(OLD.id))) EXECUTE FUNCTION clean()`, 1)
	if err != nil {
		t.Fatal(err)
	}
	calls := triggerWhenCalls(tokens, map[string]bool{"enabled": true, "lookup": true, "clean": true})
	inventory := SQLInventory{
		Triggers: []SQLTrigger{{Table: "jobs", Events: "before delete", Function: "clean", whenCalls: calls}},
		Functions: []SQLFunction{
			{Name: "clean"}, {Name: "enabled"}, {Name: "lookup", Reads: []string{"settings"}},
		},
	}
	for _, operation := range []string{"delete", "update"} {
		got, err := ExpandRuntimeSQL(inventory, RuntimeSQL{Writes: []SQLWrite{{Table: "jobs", Operation: operation}}})
		if err != nil {
			t.Fatal(err)
		}
		if operation == "delete" {
			if !reflect.DeepEqual(got.Routines, []string{"enabled", "lookup"}) || !reflect.DeepEqual(got.Reads, []string{"settings"}) {
				t.Errorf("DELETE must expand only WHEN calls for EXECUTE: %+v", got)
			}
		} else if len(got.Routines)+len(got.Reads) != 0 {
			t.Errorf("UPDATE cannot fire a DELETE trigger: %+v", got)
		}
	}
}

func TestNamedConstraintInsertGrantsSelect(t *testing.T) {
	direct, err := InspectRuntimeSQL(`INSERT INTO jobs (id) VALUES ($1)
		ON CONFLICT ON CONSTRAINT jobs_pkey DO NOTHING`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var reports GrantReports
	err = WriteServiceGrants(&reports, SQLInventory{}, map[string]string{"jobs": "project"},
		map[string]RuntimeSQL{"planning": direct},
		map[string]ExceptionTasks{"planning": {Writes: map[string]string{"project": "C3"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reports.SQL.String(), "'aster_planning_runtime', 'jobs', 'project', 'si'") {
		t.Fatalf("expected only SELECT and INSERT on jobs:\n%s", reports.SQL.String())
	}
}
