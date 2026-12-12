package importexportfixture

import (
	"database/sql"

	"ones.local/backend/internal/app/command/importsession"
	"ones.local/backend/internal/app/command/projectevents"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/tools/testworld/notificationfixture"
	"ones.local/backend/internal/tools/testworld/planningfixture"
	"ones.local/backend/internal/tools/testworld/workitemfixture"
)

// NewComposed constructs the importer with the same authority and worker
// collaborators as production on the caller's isolated database.
func NewComposed(conn *sql.DB, workItems *workitemfixture.Service, plans *planningfixture.Service) *Service {
	notifications := notificationfixture.Writer()
	return importsession.New(platformdb.NewTxManager(conn), workItems, plans, projectevents.New(notifications), notifications)
}
