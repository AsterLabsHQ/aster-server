package store_test

import (
	"context"
	"database/sql"
	"testing"

	"ones.local/backend/internal/store"
)

// The space recycle command is staged separately. Mark the parent directly to
// verify a worker responds to inherited state without updating project rows.
func setWorkerSpaceRecycled(t *testing.T, ctx context.Context, db *sql.DB, actor store.Principal, spaceID string, deleted bool) {
	t.Helper()
	_, err := db.ExecContext(ctx, `UPDATE spaces SET deleted_at = CASE WHEN $3 THEN statement_timestamp() END,
		deleted_by_member_id = CASE WHEN $3 THEN $4::text END, lifecycle_revision = lifecycle_revision + 1
		WHERE (tenant_id,id) = ($1,$2)`, actor.TenantID, spaceID, deleted, actor.MemberID)
	must(t, err)
}

// Set the tombstone directly until project recycle commands are exposed.
func setWorkerProjectRecycled(t *testing.T, ctx context.Context, db *sql.DB, actor store.Principal, projectID string, deleted bool) {
	t.Helper()
	result, err := db.ExecContext(ctx, `UPDATE projects SET
		lifecycle_revision = lifecycle_revision + 1,
		deleted_at = CASE WHEN $4 THEN statement_timestamp() END,
		deleted_by_member_id = CASE WHEN $4 THEN $3::text END
		WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID, projectID, actor.MemberID, deleted)
	must(t, err)
	affected, err := result.RowsAffected()
	must(t, err)
	if affected != 1 {
		t.Fatalf("set project tombstone affected %d rows", affected)
	}
}
