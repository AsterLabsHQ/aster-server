package model

import (
	"bytes"
	"crypto/sha256"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

func ValidateIdempotencyKey(key string) error {
	if !validate.ConfigIdentifier(key) {
		return errs.Invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	return nil
}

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
