package workitemfixture

import (
	"database/sql"

	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/usecase/nodecomplete"
)

func NodeCompletion(db *sql.DB, workItems *Service) *nodecomplete.Service {
	return nodecomplete.New(platformdb.NewTxManager(db), workItems)
}
