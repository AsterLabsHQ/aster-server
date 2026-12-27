package workitem

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// Only use full, unprojected command results. Visibility conditions must see
// the values written to records, including fields the actor cannot read.
func eventRecord(project string, record workitemmodel.Record) event.RecordFacts {
	return event.RecordFacts{
		ProjectID: project, ID: record.ID, TypeID: record.TypeID, Revision: record.Revision,
		Archived: record.ArchivedAt != nil, WorkflowID: record.WorkflowID, Values: record.Values,
	}
}

func writtenRecord(project string, record workitemmodel.Record) workitemtx.EventRecords {
	return workitemtx.EventRecords{Record: eventRecord(project, record)}
}

// EventRecordTx supplies the record for ID-only producers such as membership
// cleanup and planning commands. The row is read in the caller's transaction.
func EventRecordTx(ctx context.Context, tx *sql.Tx, tenant, project, id string) (event.RecordFacts, error) {
	var r event.RecordFacts
	if !platformid.IsValidUUIDv7(id) {
		return r, sql.ErrNoRows
	}
	var values []byte
	err := tx.QueryRowContext(ctx, `SELECT project_id,id::text,type_id,revision,deleted_at,recovered_revision,
        archived_at IS NOT NULL,flow_key,flow_config_revision,attributes
        FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`, tenant, project, id).
		Scan(&r.ProjectID, &r.ID, &r.TypeID, &r.Revision, &r.DeletedAt, &r.RecoveredRevision, &r.Archived,
			&r.WorkflowID, &r.FlowRevision, &values)
	if err != nil {
		return event.RecordFacts{}, err
	}
	err = json.Unmarshal(values, &r.Values)
	return r, err
}
