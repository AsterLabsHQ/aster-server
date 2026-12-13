package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

const (
	readDraftCellsAllSQL = `SELECT head.revision, COALESCE((SELECT jsonb_agg(item.cell ORDER BY item.row_id,item.pin)
		FROM record_plan_draft_cells item
		WHERE (item.tenant_id,item.project_id,item.record_id)=(head.tenant_id,head.project_id,head.record_id)), '[]'::jsonb)
		FROM record_plan_drafts head
		WHERE (head.tenant_id,head.project_id,head.record_id)=($1,$2,$3)`

	readDraftCellsScopedSQL = `SELECT head.revision, COALESCE((SELECT jsonb_agg(item.cell ORDER BY item.row_id,item.pin)
		FROM record_plan_draft_cells item
		WHERE (item.tenant_id,item.project_id,item.record_id)=(head.tenant_id,head.project_id,head.record_id)
		AND item.row_id=ANY($4::text[]) AND item.pin IN ('null'::jsonb,$5::jsonb)), '[]'::jsonb)
		FROM record_plan_drafts head
		WHERE (head.tenant_id,head.project_id,head.record_id)=($1,$2,$3)`

	readDraftCellsEmptySQL = `SELECT head.revision, '[]'::jsonb FROM record_plan_drafts head
		WHERE (head.tenant_id,head.project_id,head.record_id)=($1,$2,$3)`

	persistDraftCellsAllSQL = `WITH replacements AS (
		SELECT replacement.cell #>> '{edit,rowId}' AS row_id, replacement.cell,
			COALESCE(replacement.cell->'pin','null'::jsonb) AS pin
		FROM jsonb_array_elements($4::jsonb) AS replacement(cell)
	), removed AS (
		DELETE FROM record_plan_draft_cells stored
		WHERE (stored.tenant_id,stored.project_id,stored.record_id)=($1,$2,$3)
		AND NOT EXISTS (SELECT 1 FROM replacements WHERE (replacements.row_id,replacements.pin)=(stored.row_id,stored.pin))
	) INSERT INTO record_plan_draft_cells(tenant_id,project_id,record_id,row_id,cell)
	SELECT $1,$2,$3,replacements.row_id,replacements.cell FROM replacements
	ON CONFLICT (tenant_id,project_id,record_id,row_id,pin) DO UPDATE SET cell=EXCLUDED.cell
	WHERE record_plan_draft_cells.cell IS DISTINCT FROM EXCLUDED.cell`

	persistDraftCellsScopedSQL = `WITH replacements AS (
		SELECT replacement.cell #>> '{edit,rowId}' AS row_id, replacement.cell,
			COALESCE(replacement.cell->'pin','null'::jsonb) AS pin
		FROM jsonb_array_elements($4::jsonb) AS replacement(cell)
	), removed AS (
		DELETE FROM record_plan_draft_cells stored
		WHERE (stored.tenant_id,stored.project_id,stored.record_id)=($1,$2,$3)
		AND stored.row_id=ANY($5::text[]) AND stored.pin IN ('null'::jsonb,$6::jsonb)
		AND NOT EXISTS (SELECT 1 FROM replacements WHERE (replacements.row_id,replacements.pin)=(stored.row_id,stored.pin))
	) INSERT INTO record_plan_draft_cells(tenant_id,project_id,record_id,row_id,cell)
	SELECT $1,$2,$3,replacements.row_id,replacements.cell FROM replacements
	ON CONFLICT (tenant_id,project_id,record_id,row_id,pin) DO UPDATE SET cell=EXCLUDED.cell
	WHERE record_plan_draft_cells.cell IS DISTINCT FROM EXCLUDED.cell`
)

func (draft recordPlanDraftAccess) readDraftCells(ctx context.Context, rowIDs []string, pin *planningmodel.TaskTemplateOwnerNodeWorkflow) (recordPlanDraftHead, error) {
	access := draft.access
	var head recordPlanDraftHead
	var data []byte
	var err error
	switch {
	case rowIDs == nil:
		err = access.tx.QueryRowContext(ctx, readDraftCellsAllSQL, access.tenantID(), access.projectID, draft.root.ID).Scan(&head.revision, &data)
	case len(rowIDs) > 0:
		pinData, marshalErr := json.Marshal(pin)
		if marshalErr != nil {
			return recordPlanDraftHead{}, marshalErr
		}
		err = access.tx.QueryRowContext(ctx, readDraftCellsScopedSQL, access.tenantID(), access.projectID, draft.root.ID, rowIDs, string(pinData)).Scan(&head.revision, &data)
	default:
		err = access.tx.QueryRowContext(ctx, readDraftCellsEmptySQL, access.tenantID(), access.projectID, draft.root.ID).Scan(&head.revision, &data)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return head, nil
	}
	if err != nil {
		return head, err
	}
	err = json.Unmarshal(data, &head.cells)
	return head, err
}

func (draft recordPlanDraftAccess) persistDraftCells(ctx context.Context, previousRevision int64,
	cells []recordPlanDraftCell, touchedRowIDs []string, pin *planningmodel.TaskTemplateOwnerNodeWorkflow,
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
	var updated sql.Result
	if previousRevision == 0 {
		updated, err = access.tx.ExecContext(ctx, `INSERT INTO record_plan_drafts(tenant_id,project_id,record_id,revision)
			VALUES ($1,$2,$3,1) ON CONFLICT (tenant_id,project_id,record_id) DO NOTHING`,
			access.tenantID(), access.projectID, draft.root.ID)
	} else {
		updated, err = access.tx.ExecContext(ctx, `UPDATE record_plan_drafts SET revision=revision+1
			WHERE (tenant_id,project_id,record_id,revision)=($1,$2,$3,$4)`,
			access.tenantID(), access.projectID, draft.root.ID, previousRevision)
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
	if touchedRowIDs == nil {
		_, err = access.tx.ExecContext(ctx, persistDraftCellsAllSQL,
			access.tenantID(), access.projectID, draft.root.ID, string(data))
		return err
	}
	pinData, err := json.Marshal(pin)
	if err != nil {
		return err
	}
	_, err = access.tx.ExecContext(ctx, persistDraftCellsScopedSQL,
		access.tenantID(), access.projectID, draft.root.ID, string(data), touchedRowIDs, string(pinData))
	return err
}
