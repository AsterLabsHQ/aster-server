package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// readDraftCells reads the private revision and the requested cells in one
// snapshot. The workflow pin selects the current incarnation of a node row.
// Only callers with complete draft authority may pass a nil row scope.
func (draft recordPlanDraftAccess) readDraftCells(ctx context.Context, rowIDs []string, pin *taskTemplateOwnerNodeWorkflow) (recordPlanDraftHead, error) {
	access := draft.access
	args := []any{access.actor.TenantID, access.projectID, draft.root.ID}
	cells := "'[]'::jsonb"
	if rowIDs == nil || len(rowIDs) > 0 {
		cells = `COALESCE((SELECT jsonb_agg(item.cell ORDER BY item.row_id,item.pin)
			FROM record_plan_draft_cells item
			WHERE (item.tenant_id,item.project_id,item.record_id)=(head.tenant_id,head.project_id,head.record_id)`
		if rowIDs != nil {
			pinData, err := json.Marshal(pin)
			if err != nil {
				return recordPlanDraftHead{}, err
			}
			cells += " AND item.row_id=ANY($4::text[]) AND item.pin IN ('null'::jsonb,$5::jsonb)"
			args = append(args, rowIDs, string(pinData))
		}
		cells += "), '[]'::jsonb)"
	}
	var head recordPlanDraftHead
	var data []byte
	err := access.tx.QueryRowContext(ctx, `SELECT head.revision, `+cells+` FROM record_plan_drafts head
		WHERE (head.tenant_id,head.project_id,head.record_id)=($1,$2,$3)`, args...).Scan(&head.revision, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return head, nil
	}
	if err != nil {
		return head, err
	}
	err = json.Unmarshal(data, &head.cells)
	return head, err
}

// persistDraftCells advances the private head and updates only the touched
// cells for the current workflow pin. A nil touched scope is reserved for
// authorized whole-draft commands, which include all retained pins.
func (draft recordPlanDraftAccess) persistDraftCells(ctx context.Context, previousRevision int64,
	cells []recordPlanDraftCell, touchedRowIDs []string, pin *taskTemplateOwnerNodeWorkflow,
) error {
	replacements := make([]recordPlanDraftCell, 0, len(cells))
	if touchedRowIDs == nil {
		replacements = append(replacements, cells...)
	} else {
		touched := make(map[string]struct{}, len(touchedRowIDs))
		for _, id := range touchedRowIDs {
			touched[id] = struct{}{}
		}
		for _, cell := range cells {
			_, selected := touched[cell.Edit.RowID]
			if selected && (cell.Pin == nil || pin != nil && *cell.Pin == *pin) {
				replacements = append(replacements, cell)
			}
		}
	}
	data, err := json.Marshal(replacements)
	if err != nil {
		return err
	}
	access := draft.access
	args := []any{access.actor.TenantID, access.projectID, draft.root.ID}
	var updated sql.Result
	if previousRevision == 0 {
		updated, err = access.tx.ExecContext(ctx, `INSERT INTO record_plan_drafts(tenant_id,project_id,record_id,revision)
			VALUES ($1,$2,$3,1) ON CONFLICT (tenant_id,project_id,record_id) DO NOTHING`, args...)
	} else {
		updated, err = access.tx.ExecContext(ctx, `UPDATE record_plan_drafts SET revision=revision+1
			WHERE (tenant_id,project_id,record_id,revision)=($1,$2,$3,$4)`, append(args, previousRevision)...)
	}
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return staleRecordPlanDraftRevision()
	}
	// Replacement keys and removal keys are disjoint. Cells outside the
	// submitted scope never participate in either part of the write.
	writeArgs := append(args, string(data))
	var removalScope string
	if touchedRowIDs != nil {
		pinData, err := json.Marshal(pin)
		if err != nil {
			return err
		}
		removalScope = " AND stored.row_id=ANY($5::text[]) AND stored.pin IN ('null'::jsonb,$6::jsonb)"
		writeArgs = append(writeArgs, touchedRowIDs, string(pinData))
	}
	_, err = access.tx.ExecContext(ctx, `WITH replacements AS (
		SELECT replacement.cell #>> '{edit,rowId}' AS row_id, replacement.cell,
			COALESCE(replacement.cell->'pin','null'::jsonb) AS pin
		FROM jsonb_array_elements($4::jsonb) AS replacement(cell)
	), removed AS (
		DELETE FROM record_plan_draft_cells stored
		WHERE (stored.tenant_id,stored.project_id,stored.record_id)=($1,$2,$3)`+removalScope+`
		AND NOT EXISTS (SELECT 1 FROM replacements WHERE (replacements.row_id,replacements.pin)=(stored.row_id,stored.pin))
	) INSERT INTO record_plan_draft_cells(tenant_id,project_id,record_id,row_id,cell)
	SELECT $1,$2,$3,replacements.row_id,replacements.cell FROM replacements
	ON CONFLICT (tenant_id,project_id,record_id,row_id,pin) DO UPDATE SET cell=EXCLUDED.cell
	WHERE record_plan_draft_cells.cell IS DISTINCT FROM EXCLUDED.cell`, writeArgs...)
	return err
}
