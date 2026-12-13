package importexportfixture

import (
	"database/sql"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/importsession"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

// NewComposed constructs the importer with the same authority and worker
// collaborators as production on the caller's isolated database.
func NewComposed(conn *sql.DB, workItems *workitemfixture.Service, plans *planningfixture.Service) *Service {
	notifications := notificationfixture.Writer()
	return importsession.New(platformdb.NewTxManager(conn), workItems, plans, projectevents.New(notifications), notifications)
}
