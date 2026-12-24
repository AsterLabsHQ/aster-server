package views

import (
	"context"
	"database/sql"

	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// RowDetails are the parts of a listed item that do not depend on the selected
// columns: its own plan, and its status in the workflow version that it uses.
type RowDetails struct {
	Schedule                                *viewsquery.Schedule
	StatusName, StatusCategory, StatusColor string
}

// ReadRowDetailsTx reads the details of items that the caller may read, in the
// order of their projects and IDs.
func ReadRowDetailsTx(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs, ids []string) ([]RowDetails, error) {
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(to_char(r.planned_start_date, 'YYYY-MM-DD'), ''),
			COALESCE(to_char(r.planned_due_date, 'YYYY-MM-DD'), ''), r.estimate_minutes,
			COALESCE(status.definition->>'name', ''), COALESCE(status.definition->>'category', ''),
			`+platformdb.RecordStatusColorSQL+`
		FROM unnest($2::text[], $3::uuid[]) WITH ORDINALITY AS listed(project_id, id, place)
		LEFT JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, listed.project_id, listed.id)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT definition FROM jsonb_array_elements(flow.snapshot->'statuses') AS definition WHERE definition->>'id' = r.status LIMIT 1
		) status ON true
		ORDER BY listed.place`, tenantID, projectIDs, ids)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (RowDetails, error) {
		var item RowDetails
		var schedule viewsquery.Schedule
		err := row.Scan(&schedule.StartDate, &schedule.DueDate, &schedule.EstimateMinutes, &item.StatusName, &item.StatusCategory, &item.StatusColor)
		if schedule != (viewsquery.Schedule{}) {
			item.Schedule = &schedule
		}
		return item, err
	})
}

func (access readAccess) completeRows(ctx context.Context, rows []viewsquery.TreeRow) error {
	if len(rows) == 0 {
		return nil
	}
	projectIDs, ids := make([]string, len(rows)), make([]string, len(rows))
	for i, row := range rows {
		projectIDs[i], ids[i] = access.projectID, row.Record.ID
	}
	details, err := ReadRowDetailsTx(ctx, access.tx, access.caller.Subject.TenantID(), projectIDs, ids)
	if err != nil {
		return err
	}
	for i, found := range details {
		record := &rows[i].Record
		record.Schedule, record.StatusName, record.StatusCategory, record.StatusColor = found.Schedule, found.StatusName, found.StatusCategory, found.StatusColor
	}
	return nil
}
