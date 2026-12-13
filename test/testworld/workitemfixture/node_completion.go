package workitemfixture

import (
	"database/sql"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
)

func NodeCompletion(db *sql.DB, workItems *Service) *nodecomplete.Service {
	return nodecomplete.New(platformdb.NewTxManager(db), workItems)
}
