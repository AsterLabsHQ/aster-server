package workitem_test

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func TestDeleteRecordPresetsForTypesTx(t *testing.T) {
	db := openWorkItemTestDB(t)
	ctx := t.Context()
	execWI(t, db, `INSERT INTO record_presets (tenant_id, project_id, type_id, id, name, created_by_member_id) VALUES
		('t', 'p', 'story', '019b76da-a800-7afb-8cc7-19e3a0ae7731', 'A', 'former'),
		('t', 'p', 'bug',   '019b76da-a800-7afb-8cc7-19e3a0ae7732', 'B', 'former'),
		('t', 'p', 'task',  '019b76da-a800-7afb-8cc7-19e3a0ae7733', 'C', 'former'),
		('t', 'q', 'story', '019b76da-a800-7afb-8cc7-19e3a0ae7731', 'D', 'former'),
		('u', 'p', 'story', '019b76da-a800-7afb-8cc7-19e3a0ae7731', 'E', 'former')`)

	tx, err := db.BeginTx(ctx, nil)
	mustWI(t, err)
	defer tx.Rollback()
	check := func(want string) {
		t.Helper()
		var names string
		mustWI(t, tx.QueryRowContext(ctx, `SELECT string_agg(name, '' ORDER BY name) FROM record_presets`).Scan(&names))
		if names != want {
			t.Fatalf("surviving presets = %q, want %q", names, want)
		}
	}
	// Publication previews install the proposed definition inside a savepoint.
	_, err = tx.ExecContext(ctx, "SAVEPOINT preview")
	mustWI(t, err)
	mustWI(t, workitem.DeleteRecordPresetsForTypesTx(ctx, tx, "t", "p", []string{"story", "bug"}))
	check("CDE")
	_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT preview")
	mustWI(t, err)
	check("ABCDE")
}
