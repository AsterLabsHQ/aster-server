package outbox

import (
	"database/sql"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

var _ eventbusbiz.MessageRelayQueue = (*Service)(nil)

// Service leases messages for publication and reports relay and inbox backlog.
type Service struct {
	tx *platformdb.TxManager
}

// NewService constructs an outbox service backed by txManager.
func NewService(txManager *platformdb.TxManager) *Service {
	return &Service{tx: txManager}
}

func (s *Service) db() (*sql.DB, error) {
	if s == nil || s.tx == nil || s.tx.DB() == nil {
		return nil, platformdb.ErrNilDB
	}
	return s.tx.DB(), nil
}
