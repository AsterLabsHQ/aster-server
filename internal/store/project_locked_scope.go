package store

import (
	"context"
	"database/sql"
)

// Recheck in a fresh read-committed statement after the project row lock. A
// space lifecycle change locks its child projects before changing space state.
func lockedProjectScopeActive(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1, $2)`, tenantID, projectID).Scan(&active)
	return active, err
}
