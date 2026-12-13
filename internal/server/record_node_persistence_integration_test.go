package server_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func assertNodeLedgerConstraints(t *testing.T, db *sql.DB, tenantID, projectID, recordID string) {
	t.Helper()
	ctx := t.Context()
	const insert = `INSERT INTO record_node_attempts (tenant_id, project_id, record_id, node_id, attempt, snapshot)
		VALUES ($1, $2, $3, 'intake', 2, $4::jsonb)`
	var pgErr *pgconn.PgError
	for _, snapshot := range []string{`{"nodeId":"quick","attempt":2}`, `{"nodeId":"intake","attempt":1}`, `{}`} {
		_, err := db.ExecContext(ctx, insert, tenantID, projectID, recordID, snapshot)
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("expected snapshot identity check failure for %s, got %v", snapshot, err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, insert, tenantID, projectID, recordID, `{"nodeId":"intake","attempt":2}`)
	must(t, err)
	err = tx.Commit()
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "record_node_attempts_current_unique" {
		t.Fatalf("expected one-current-attempt commit failure, got %v", err)
	}
}
