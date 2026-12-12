package events

import (
	"database/sql"

	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/eventbus"
)

var _ eventbus.RelayQueue = (*Service)(nil)

// Service owns event relay leasing, broker event projection, partition offset
// tracking, projection rebuilds, pipeline inspection, and backlog snapshots.
type Service struct {
	tx *platformdb.TxManager
}

// NewService constructs an eventkit service backed by txManager.
func NewService(txManager *platformdb.TxManager) *Service {
	return &Service{tx: txManager}
}

func (s *Service) db() (*sql.DB, error) {
	if s == nil || s.tx == nil || s.tx.DB() == nil {
		return nil, platformdb.ErrNilDB
	}
	return s.tx.DB(), nil
}
