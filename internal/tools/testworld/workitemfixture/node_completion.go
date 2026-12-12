package workitemfixture

import (
	"database/sql"

	"ones.local/backend/internal/app/command/nodecomplete"
	platformdb "ones.local/backend/internal/platform/db"
)

func NodeCompletion(db *sql.DB, workItems *Service) *nodecomplete.Service {
	return nodecomplete.New(platformdb.NewTxManager(db), workItems)
}
