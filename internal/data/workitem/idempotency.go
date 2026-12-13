package workitem

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

const idempotencyConflictMessage = "该幂等键已用于不同的请求"

type idempotencyReceiptScope struct {
	tenantID, projectID, operation, key string
	memberID, installationID, recordID  string
}

func newIdempotencyReceiptScope(actor workitembiz.Actor, projectID, operation, key string) idempotencyReceiptScope {
	scope := idempotencyReceiptScope{tenantID: actor.TenantID(), projectID: projectID, operation: operation, key: key}
	if actor.IsApplication() {
		scope.installationID = actor.InstallationID()
	} else {
		scope.memberID = actor.MemberID()
	}
	return scope
}

type idempotencyReceipt struct {
	requestHash []byte
	response    []byte
}

// lockIdempotencyReceiptScope serializes creation before the initial receipt
// lookup. An INSERT conflict after executing creation would otherwise abort the
// transaction, even though the winner's receipt can be replayed.
func lockIdempotencyReceiptScope(ctx context.Context, tx *sql.Tx, scope idempotencyReceiptScope) error {
	// Use a separate statement so the receipt lookup takes a fresh PostgreSQL
	// READ COMMITTED snapshot after the winning transaction releases the lock.
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		jsonb_build_array('work_item_create_receipt', $1::text, $2::text, $3::text,
			$4::text, $5::text, $6::text, $7::text)::text, 0))`,
		scope.tenantID, scope.projectID, scope.operation, scope.key, scope.memberID, scope.installationID, scope.recordID)
	return err
}

func (receipt idempotencyReceipt) requireHash(digest [sha256.Size]byte, message string) error {
	if !bytes.Equal(receipt.requestHash, digest[:]) {
		return conflict("idempotency_conflict", message)
	}
	return nil
}

const (
	idempotencyReceiptReadSQL = `SELECT request_hash, response FROM idempotency_keys WHERE `
	idempotencyReceiptKeySQL  = `tenant_id=$1 AND project_id=$2 AND operation=$3 AND key=$4`
	memberProjectReceiptSQL   = idempotencyReceiptReadSQL + idempotencyReceiptKeySQL + ` AND member_id=$5 AND record_id IS NULL`
	memberRecordReceiptSQL    = idempotencyReceiptReadSQL + idempotencyReceiptKeySQL + ` AND member_id=$5 AND record_id=$6::uuid`
	installationReceiptSQL    = idempotencyReceiptReadSQL + idempotencyReceiptKeySQL + ` AND installation_id=$5 AND record_id IS NULL`
)

func lookupIdempotencyReceipt(ctx context.Context, tx *sql.Tx, scope idempotencyReceiptScope) (*idempotencyReceipt, error) {
	var row *sql.Row
	switch {
	case scope.installationID != "":
		row = tx.QueryRowContext(ctx, installationReceiptSQL,
			scope.tenantID, scope.projectID, scope.operation, scope.key, scope.installationID)
	case scope.recordID != "":
		row = tx.QueryRowContext(ctx, memberRecordReceiptSQL,
			scope.tenantID, scope.projectID, scope.operation, scope.key, scope.memberID, scope.recordID)
	default:
		row = tx.QueryRowContext(ctx, memberProjectReceiptSQL,
			scope.tenantID, scope.projectID, scope.operation, scope.key, scope.memberID)
	}
	var receipt idempotencyReceipt
	if err := row.Scan(&receipt.requestHash, &receipt.response); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &receipt, nil
}

func saveIdempotencyReceipt(ctx context.Context, tx *sql.Tx, scope idempotencyReceiptScope, digest [sha256.Size]byte, response any) error {
	payload, err := json.Marshal(response)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
		(tenant_id,project_id,operation,key,member_id,installation_id,record_id,request_hash,response)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),NULLIF($7,'')::uuid,$8,$9)`,
		scope.tenantID, scope.projectID, scope.operation, scope.key, scope.memberID, scope.installationID, scope.recordID, digest[:], string(payload))
	return err
}
