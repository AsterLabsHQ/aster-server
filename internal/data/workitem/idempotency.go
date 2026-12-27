package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const idempotencyConflictMessage = "该幂等键已用于不同的请求"

// lockIdempotencyReceiptScope serializes creation before the initial receipt
// lookup. An INSERT conflict after executing creation would otherwise abort the
// transaction, even though the winner's receipt can be replayed.
func lockIdempotencyReceiptScope(ctx context.Context, tx *sql.Tx, scope workitemmodel.IdempotencyReceiptScope) error {
	// Use a separate statement so the receipt lookup takes a fresh PostgreSQL
	// READ COMMITTED snapshot after the winning transaction releases the lock.
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		jsonb_build_array('work_item_create_receipt', $1::text, $2::text, $3::text,
			$4::text, $5::text, $6::text, $7::text)::text, 0))`,
		scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.MemberID, scope.InstallationID, scope.RecordID)
	return err
}

func lookupIdempotencyReceipt(ctx context.Context, tx *sql.Tx, scope workitemmodel.IdempotencyReceiptScope) (*workitemmodel.StoredIdempotencyReceipt, error) {
	var row *sql.Row
	switch {
	case scope.InstallationID != "":
		row = tx.QueryRowContext(ctx, workitemtx.IdempotencyReceiptReadSQL+workitemtx.InstallationReceiptSQL,
			scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.InstallationID)
	case scope.RecordID != "":
		row = tx.QueryRowContext(ctx, workitemtx.IdempotencyReceiptReadSQL+workitemtx.MemberRecordReceiptSQL,
			scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.MemberID, scope.RecordID)
	default:
		row = tx.QueryRowContext(ctx, workitemtx.IdempotencyReceiptReadSQL+workitemtx.MemberProjectReceiptSQL,
			scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.MemberID)
	}
	var receipt workitemmodel.StoredIdempotencyReceipt
	if err := row.Scan(&receipt.RequestHash, &receipt.Response); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &receipt, nil
}

func saveIdempotencyReceipt(ctx context.Context, tx *sql.Tx, scope workitemmodel.IdempotencyReceiptScope, digest [sha256.Size]byte, response any) error {
	payload, err := json.Marshal(response)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
		(tenant_id,project_id,operation,key,member_id,installation_id,record_id,request_hash,response)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),NULLIF($7,'')::uuid,$8,$9)`,
		scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.MemberID, scope.InstallationID, scope.RecordID, digest[:], string(payload))
	return err
}
