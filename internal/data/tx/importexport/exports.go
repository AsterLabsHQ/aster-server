package importexport

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

// ExportCollaborators read the work items of a background export with the
// current access of its owner, and record its audit events.
type ExportCollaborators struct {
	Authorize func(context.Context, *sql.Tx, authz.Subject, string) error
	// Check normalizes a request and tests it like the direct export does.
	Check  func(context.Context, *sql.Tx, authz.Subject, string, *workitemquery.RecordExportInput) error
	Render func(context.Context, authz.Subject, string, workitemquery.RecordExportInput, workitemquery.ExportProgress) (workitemquery.RecordExportFile, error)
	// Readable reports whether the owner can still read what a file contains.
	Readable    func(context.Context, *sql.Tx, authz.Subject, string, []string, workitemquery.RecordExportFile) (bool, error)
	AppendEvent func(context.Context, *sql.Tx, importexportmodel.Actor, string, string, string, any) error
}
