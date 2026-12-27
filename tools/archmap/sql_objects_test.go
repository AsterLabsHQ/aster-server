package archmap

import (
	"slices"
	"testing"
)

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
	routine, err := inspectSQLFunction(definition, "platform", nil, nil)
	if err != nil {
		t.Fatalf("static trigger or privilege classified as dynamic SQL: %v", err)
	}
	if !slices.Equal(routine.Reads, []string{"tenants"}) {
		t.Fatalf("expected only the query after REVOKE to read a table, got %v", routine.Reads)
	}
}

func TestAddedColumnForeignKey(t *testing.T) {
	tokens, err := tokenizeSQL("ALTER TABLE jobs ADD COLUMN IF NOT EXISTS owner_id bigint REFERENCES users(id) ON UPDATE CASCADE", 1)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := inspectSQLForeignKeys(sqlDefinition{name: "jobs", tokens: tokens, start: 3}, map[string]string{"jobs": "platform", "users": "identity"})
	if err != nil || len(keys) != 1 || !slices.Equal(keys[0].Columns, []string{"owner_id"}) || keys[0].OnUpdate != "cascade" {
		t.Fatalf("foreign key on added column = %+v, %v", keys, err)
	}
}

func TestForeignKeyTiming(t *testing.T) {
	for clause, want := range map[string]string{
		"NOT DEFERRABLE": "", "DEFERRABLE": "initially immediate",
		"DEFERRABLE INITIALLY DEFERRED": "initially deferred", "INITIALLY DEFERRED": "initially deferred",
	} {
		tokens, err := tokenizeSQL("CREATE TABLE jobs (owner_id bigint REFERENCES users(id) "+clause+")", 1)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := inspectSQLForeignKeys(sqlDefinition{name: "jobs", tokens: tokens, start: 3}, map[string]string{"jobs": "platform", "users": "identity"})
		if err != nil || len(keys) != 1 || keys[0].Deferrability != want {
			t.Errorf("%s: keys = %+v, %v", clause, keys, err)
		}
	}
}
