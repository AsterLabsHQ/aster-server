package importexport

import (
	"context"
	"database/sql"

	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
)

// Collaborators delegates project and identity facts to their owning contexts.
type Collaborators struct {
	CellRules                 importexportmodel.CellRules
	Execution                 ExecutionCollaborators
	RejectAutomationExecution func(context.Context, importexportmodel.Actor) error
	AuthorizeRecordForm       func(context.Context, *sql.Tx, importexportmodel.Actor, string) (int64, error)
	LoadAccess                func(context.Context, *sql.Tx, importexportmodel.Actor, string) (importexportmodel.ProjectAccess, error)
	LoadMemberDirectory       func(context.Context, *sql.Tx, string, string) ([]importexportmodel.Member, error)
	LoadCrossSpaceRelation    func(context.Context, *sql.Tx, string, string) (importexportmodel.CrossSpaceRelation, error)
}
