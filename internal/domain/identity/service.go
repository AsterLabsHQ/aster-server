// Package identity owns tenant membership, accounts, and member credentials.
package identity

import platformdb "ones.local/backend/internal/platform/db"

// Service manages identity operations and their transaction boundaries.
type Service struct {
	tx *platformdb.TxManager
}

func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}
