package workitemcontract

import (
	"bytes"
	"crypto/sha256"

	"ones.local/backend/internal/platform/errs"
)

const (
	IdempotencyReceiptReadSQL   = `SELECT request_hash, response FROM idempotency_keys WHERE `
	IdempotencyReceiptExistsSQL = `SELECT 1 FROM idempotency_keys WHERE `
	IdempotencyReceiptKeySQL    = `tenant_id=$1 AND project_id=$2 AND operation=$3 AND key=$4`
	MemberProjectReceiptSQL     = IdempotencyReceiptKeySQL + ` AND member_id=$5 AND record_id IS NULL`
	MemberRecordReceiptSQL      = IdempotencyReceiptKeySQL + ` AND member_id=$5 AND record_id=$6::uuid`
	InstallationReceiptSQL      = IdempotencyReceiptKeySQL + ` AND installation_id=$5 AND record_id IS NULL`
)

// IdempotencyReceiptScope identifies one idempotency key lookup/save scope.
type IdempotencyReceiptScope struct {
	TenantID       string
	ProjectID      string
	Operation      string
	Key            string
	MemberID       string
	InstallationID string
	RecordID       string
}

// NewIdempotencyReceiptScope builds a project-level scope for actor.
func NewIdempotencyReceiptScope(actor Actor, projectID, operation, key string) IdempotencyReceiptScope {
	scope := IdempotencyReceiptScope{
		TenantID:  actor.TenantID(),
		ProjectID: projectID,
		Operation: operation,
		Key:       key,
	}
	if actor.IsApplication() {
		scope.InstallationID = actor.InstallationID()
	} else {
		scope.MemberID = actor.MemberID()
	}
	return scope
}

// StoredIdempotencyReceipt holds one looked-up idempotency key row.
type StoredIdempotencyReceipt struct {
	RequestHash []byte
	Response    []byte
}

// RequireHash verifies the stored request digest matches digest.
func (receipt StoredIdempotencyReceipt) RequireHash(digest [sha256.Size]byte, message string) error {
	if !bytes.Equal(receipt.RequestHash, digest[:]) {
		return errs.Conflict("idempotency_conflict", message)
	}
	return nil
}
