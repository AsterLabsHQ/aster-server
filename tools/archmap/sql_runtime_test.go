package archmap

import (
	"reflect"
	"testing"
)

func TestInspectRuntimeSQLLockTableEnforcesTargetsAndMode(t *testing.T) {
	effects, err := InspectRuntimeSQL(
		`LOCK TABLE message_inbox, public.message_quarantine IN SHARE ROW EXCLUSIVE MODE`,
		nil, nil,
	)
	if err != nil {
		t.Fatalf("InspectRuntimeSQL valid LOCK TABLE: %v", err)
	}
	want := []SQLWrite{
		{Operation: "lock", Table: "message_inbox", Line: 1},
		{Operation: "lock", Table: "public.message_quarantine", Line: 1},
	}
	if !reflect.DeepEqual(effects.Writes, want) {
		t.Fatalf("LOCK TABLE writes = %#v, want %#v", effects.Writes, want)
	}
	for _, bad := range []string{
		`LOCK TABLE`,
		`LOCK TABLE message_inbox IN BOGUS MODE`,
		`LOCK TABLE message_inbox EXTRA`,
	} {
		if _, err := InspectRuntimeSQL(bad, nil, nil); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
