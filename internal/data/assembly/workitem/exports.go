package workitem

import (
	"context"
	"database/sql"

	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
)

// NewExportRepo connects background exports to the work item query and the
// object store. A process without file storage passes nil.
func NewExportRepo(tx *platformdb.TxManager, query *queryworkitem.Service, store filestore.Store) *importexport.Exports {
	files, _ := store.(importexport.ExportFiles)
	return importexport.NewExports(tx, importexporttx.ExportCollaborators{
		Authorize: queryworkitem.AuthorizeRecordExportsTx,
		Check:     queryworkitem.CheckRecordExportTx,
		Render:    query.RenderRecordExport,
		Readable:  queryworkitem.RecordExportReadableTx,
		AppendEvent: func(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID, eventType, exportID string, data any) error {
			author := workitemmodel.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
			return projectevents.AuditWriter{}.AppendProjectEvent(ctx, tx, author, projectID, eventType,
				workitemmodel.ProjectEventResource{Type: "record_export", ID: exportID}, data)
		},
	}, files)
}
