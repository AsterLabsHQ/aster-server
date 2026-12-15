package archmap

import (
	"slices"
	"testing"
)

func TestRuntimeRowLocks(t *testing.T) {
	for _, test := range []struct {
		sql  string
		want []string
	}{
		{`SELECT 'FOR SHARE' FROM users /* FOR UPDATE */`, nil},
		{`SELECT * FROM projects AS p JOIN members m ON true JOIN tenants t ON true
			WHERE EXISTS (SELECT 1 FROM users p) FOR SHARE OF p, m SKIP LOCKED`, []string{"members", "projects"}},
		{`SELECT * FROM projects p, ONLY public."users" AS u WHERE EXISTS
			(SELECT 1 FROM tenants u FOR KEY SHARE OF u) FOR NO KEY UPDATE OF p`, []string{"projects", "tenants"}},
		{`WITH q AS (SELECT * FROM projects) SELECT * FROM q, users
			WHERE EXISTS (SELECT 1 FROM tenants) FOR SHARE`, []string{"users"}},
		{`SELECT * FROM (SELECT id FROM projects WHERE EXISTS (SELECT 1 FROM users)) p,
			roles r FOR UPDATE OF p FOR SHARE OF r`, []string{"projects", "roles"}},
		{`SELECT * FROM (users u JOIN projects p USING (id)) FOR UPDATE OF p`, []string{"projects"}},
		{`WITH picked AS (SELECT * FROM queue q FOR UPDATE OF q SKIP LOCKED)
			UPDATE jobs SET state = 'done' FROM picked WHERE jobs.id = picked.id`, []string{"queue"}},
	} {
		got, err := InspectRuntimeSQL(test.sql, nil, nil)
		if err != nil || !slices.Equal(got.Locks, test.want) {
			t.Errorf("%s: locks = %v, %v, want %v", test.sql, got.Locks, err, test.want)
		}
	}
	if _, err := InspectRuntimeSQL("SELECT * FROM users u FOR SHARE OF unknown", nil, nil); err == nil {
		t.Fatal("accepted an unresolved locking alias")
	}
}

func TestExpandRuntimeSQL(t *testing.T) {
	direct, err := InspectRuntimeSQL(`WITH inserted AS (
		INSERT INTO a VALUES (1) ON CONFLICT (id) DO UPDATE SET value = 1 RETURNING id
	) INSERT INTO b SELECT id FROM inserted ON CONFLICT DO NOTHING;
	SELECT * FROM scope WHERE matches() FOR SHARE OF scope`, map[string]bool{"matches": true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(direct.Upserts, []string{"a"}) || len(direct.Writes) != 2 {
		t.Fatalf("direct SQL effects = %+v", direct)
	}
	inventory := SQLInventory{
		Views: []SQLView{
			{Name: "scope", Reads: []string{"active"}},
			{Name: "active", Reads: []string{"members"}, Calls: []string{"visible"}},
		},
		Functions: []SQLFunction{
			{Name: "matches", Reads: []string{"scope"}},
			{Name: "visible", Calls: []string{"matches"}},
			{Name: "stamp", Calls: []string{"helper"}, Writes: []SQLWrite{{Table: "c", Operation: "insert"}}},
			{Name: "helper", Reads: []string{"users"}},
		},
		Triggers: []SQLTrigger{
			{Table: "a", Events: "after update", Function: "stamp"},
			{Table: "c", Events: "after insert or delete", Function: "stamp"},
			{Table: "members", Events: "after update", Function: "lock_must_not_fire"},
			{Table: "b", Events: "after update", Function: "do_nothing_must_not_fire"},
		},
	}
	got, err := ExpandRuntimeSQL(inventory, direct)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Locks, []string{"members"}) ||
		!slices.Equal(got.Routines, []string{"helper", "matches", "visible"}) ||
		!slices.Equal(got.Reads, []string{"a", "active", "inserted", "members", "scope", "users"}) ||
		!slices.Contains(got.Writes, SQLWrite{Table: "c", Operation: "insert"}) {
		t.Fatalf("expanded effects = %+v", got)
	}
}

func TestImplicitRuntimeCallsFromBaseline(t *testing.T) {
	inventory, err := InspectServiceSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ExpandRuntimeSQL(inventory, RuntimeSQL{Writes: []SQLWrite{
		{Table: "records", Operation: "insert"},
		{Table: "record_node_attempts", Operation: "update"},
		{Table: "audit_events", Operation: "insert"},
		{Table: "space_audit_events", Operation: "insert"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"record_node_attempt_shared_facts", "project_configuration_audit_allows", "space_audit_actor_is_local"} {
		if !slices.Contains(got.Routines, name) {
			t.Errorf("missing implicit EXECUTE on %s in %v", name, got.Routines)
		}
	}
	if !slices.Contains(got.Writes, SQLWrite{Table: "record_field_clocks", Operation: "update"}) {
		t.Errorf("missing ON CONFLICT UPDATE through records trigger in %v", got.Writes)
	}
}

func TestFunctionPrivileges(t *testing.T) {
	parse := func(security string) (SQLFunction, error) {
		sql := `CREATE FUNCTION guarded() RETURNS void LANGUAGE plpgsql ` + security + ` AS $$
		BEGIN
			PERFORM 1 FROM projects p FOR SHARE OF p;
			EXECUTE 'SELECT * FROM users FOR UPDATE';
		END $$`
		tokens, err := tokenizeSQL(sql, 1)
		if err != nil {
			t.Fatal(err)
		}
		return inspectSQLFunction(sqlDefinition{name: "guarded", tokens: tokens, start: 3, service: true},
			"workitem", map[string]bool{"projects": true, "users": true}, nil, serviceSQLReads)
	}
	if _, err := parse("SECURITY DEFINER"); err == nil {
		t.Fatal("accepted SECURITY DEFINER in service inventory")
	}
	fn, err := parse("SECURITY INVOKER")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ExpandRuntimeSQL(SQLInventory{Functions: []SQLFunction{fn}}, RuntimeSQL{Routines: []string{"guarded"}})
	if err != nil || !slices.Equal(got.Locks, []string{"projects", "users"}) {
		t.Fatalf("function locks = %v, %v", got.Locks, err)
	}
}
