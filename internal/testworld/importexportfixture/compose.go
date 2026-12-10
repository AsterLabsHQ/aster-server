package importexportfixture

import (
	"database/sql"

	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/planningfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/usecase/importsession"
	"ones.local/backend/internal/usecase/projectevents"
)

// NewComposed constructs the importer with the same authority and worker
// collaborators as production on the caller's isolated database.
func NewComposed(conn *sql.DB, workItems *workitemfixture.Service, plans *planningfixture.Service) *Service {
	notifications := notificationfixture.Writer()
	return importsession.New(platformdb.NewTxManager(conn), workItems, plans, projectevents.New(notifications), notifications)
}
