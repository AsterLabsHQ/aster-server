package definition

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestTypeRemovalRequiresPresetCleanup(t *testing.T) {
	scope := configScope{service: NewService(nil), tx: new(sql.Tx), tenant: "tenant", project: "project"}
	types := []Type{{ID: "keep"}, {ID: "drop"}}
	if err := scope.removeOldTypes(t.Context(), types, types); err != nil {
		t.Fatalf("unchanged types required cleanup: %v", err)
	}
	if err := scope.removeOldTypes(t.Context(), types, types[:1]); !errors.Is(err, errMissingRecordPresetPruner) {
		t.Fatalf("removing a type without cleanup = %v", err)
	}

	failure := errors.New("cleanup failed")
	scope.service = NewService(nil, WithRecordPresetPruner(func(_ context.Context, tx *sql.Tx, tenant, project, kind string) error {
		if tx != scope.tx || tenant != scope.tenant || project != scope.project || kind != "drop" {
			t.Fatalf("cleanup escaped the publication scope: %s/%s/%s", tenant, project, kind)
		}
		return failure
	}))
	if err := scope.removeOldTypes(t.Context(), types, types[:1]); !errors.Is(err, failure) {
		t.Fatalf("cleanup failure did not stop publication: %v", err)
	}
}
