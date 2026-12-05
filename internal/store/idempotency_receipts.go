package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
)

const idempotencyConflictMessage = "该幂等键已用于不同的请求"

type idempotencyReceiptScope struct {
	tenantID, projectID, operation, key string
	memberID, installationID, recordID  string
}

func newIdempotencyReceiptScope(actor Principal, projectID, operation, key string) idempotencyReceiptScope {
	scope := idempotencyReceiptScope{tenantID: actor.TenantID, projectID: projectID, operation: operation, key: key}
	if actor.IsApplication() {
		scope.installationID = actor.InstallationID
	} else {
		scope.memberID = actor.MemberID
	}
	return scope
}

type idempotencyReceipt struct {
	requestHash []byte
	response    []byte
}

// Verify the hash after any command-specific replay authorization. Commands
// must not reveal that a receipt exists if its result is no longer visible.
func (receipt idempotencyReceipt) requireHash(digest [sha256.Size]byte, message string) error {
	if !bytes.Equal(receipt.requestHash, digest[:]) {
		return conflict("idempotency_conflict", message)
	}
	return nil
}

const (
	idempotencyReceiptReadSQL   = `SELECT request_hash, response FROM idempotency_keys WHERE `
	idempotencyReceiptExistsSQL = `SELECT 1 FROM idempotency_keys WHERE `
	idempotencyReceiptKeySQL    = `tenant_id=$1 AND project_id=$2 AND operation=$3 AND key=$4`
	memberProjectReceiptSQL     = idempotencyReceiptKeySQL + ` AND member_id=$5 AND record_id IS NULL`
	memberRecordReceiptSQL      = idempotencyReceiptKeySQL + ` AND member_id=$5 AND record_id=$6::uuid`
	installationReceiptSQL      = idempotencyReceiptKeySQL + ` AND installation_id=$5 AND record_id IS NULL`
)

// Read and persist receipts in the command's transaction. The command retains
// its existing authorization, business locks and response representation.
func lookupIdempotencyReceipt(ctx context.Context, tx *sql.Tx, scope idempotencyReceiptScope) (*idempotencyReceipt, error) {
	var row *sql.Row
	switch {
	case scope.installationID != "":
		row = tx.QueryRowContext(ctx, idempotencyReceiptReadSQL+installationReceiptSQL,
			scope.tenantID, scope.projectID, scope.operation, scope.key, scope.installationID)
	case scope.recordID != "":
		row = tx.QueryRowContext(ctx, idempotencyReceiptReadSQL+memberRecordReceiptSQL,
			scope.tenantID, scope.projectID, scope.operation, scope.key, scope.memberID, scope.recordID)
	default:
		row = tx.QueryRowContext(ctx, idempotencyReceiptReadSQL+memberProjectReceiptSQL,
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
