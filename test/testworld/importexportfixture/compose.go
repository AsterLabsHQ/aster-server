package importexportfixture

import (
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

// NewComposed constructs the importer with the same authority and worker
// collaborators as production on the caller's isolated database.
func NewComposed(conn *sql.DB, workItems *workitemfixture.Service, plans *planningfixture.Service) *Service {
	return workitem.NewImportRepo(platformdb.NewTxManager(conn), workItems, plans, crossspacetx.Hooks{})
}
