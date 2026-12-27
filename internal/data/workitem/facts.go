package workitem

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

// EventRecordTx reads the work-item state after the command's writes. In
// particular a deletion needs the retained row and its actual deletion time.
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
