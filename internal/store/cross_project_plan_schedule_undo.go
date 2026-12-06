package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

type crossProjectPlanScheduleAppliedPlan struct {
	CrossProjectPlanReference
	Changes []recordPlanScheduleAppliedChange `json:"changes"`
}

type crossProjectPlanScheduleApplicationReceipt struct {
	Plans             []crossProjectPlanScheduleAppliedPlan `json:"plans"`
	Fence             string                                `json:"fence"`
	ChangeContainment *crossProjectPlanChangeContainment    `json:"changeContainment,omitempty"`
}

func saveCrossProjectPlanScheduleApplication(ctx context.Context, tx *sql.Tx, actor Principal, initiatingProjectID string, snapshot crossProjectPlanScheduleSnapshot,
	plans []crossProjectPlanScheduleAppliedPlan) (string, error) {
	fence, err := snapshot.undoFence()
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(crossProjectPlanScheduleApplicationReceipt{Plans: plans, Fence: fence, ChangeContainment: snapshot.changeContainment})
	if err != nil {
		return "", err
	}
	id := uuid.NewString()
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_project_plan_schedule_applications
		(tenant_id, id, actor_member_id, initiating_project_id, receipt)
		VALUES ($1, $2, $3, $4, $5)`, actor.TenantID, id, actor.MemberID, initiatingProjectID, string(body))
	return id, err
}

func (s *Store) UndoCrossProjectPlanSchedule(ctx context.Context, actor Principal, applicationID string) (CrossProjectPlanScheduleApplyResult, error) {
	ctx = s.withNotificationWriter(ctx)
	id, err := uuid.Parse(applicationID)
	if err != nil || id.String() != applicationID {
		return CrossProjectPlanScheduleApplyResult{}, invalid("invalid_cross_project_plan_schedule_application", "须提供有效的联合排期应用标识")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	defer tx.Rollback()

	ctx, err = authorizeScheduleTopology(ctx, tx, actor, true)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	initiatingProjectID, err := authorizeCrossProjectScheduleReceiptAnchor(ctx, tx, actor, applicationID)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	// Read the immutable scope before locking its projects in canonical order.
	receipt, err := loadCrossProjectPlanScheduleApplication(ctx, tx, actor, applicationID, initiatingProjectID)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	plans := make([]CrossProjectPlanReference, 0, len(receipt.Plans))
	projects := make([]string, 0, len(receipt.Plans))
	for _, plan := range receipt.Plans {
		plans = append(plans, plan.CrossProjectPlanReference)
		projects = append(projects, plan.ProjectID)
	}
	revisions, err := completeScheduleProjectRevisions(ctx, tx, actor, projects, true)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	replay, err := loadCrossProjectPlanScheduleUndoResult(ctx, tx, actor, applicationID)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if replay != nil {
		if err := authorizeCrossProjectPlanScheduleUndoReplay(ctx, tx, actor, receipt); err != nil {
			return CrossProjectPlanScheduleApplyResult{}, err
		}
		return *replay, tx.Commit()
	}

	snapshot, err := s.loadCrossProjectPlanScheduleSnapshot(ctx, tx, actor, revisions, plans, true)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, crossProjectPlanScheduleUndoScopeError(err)
	}
	if err := snapshot.requirePlanPublication(ctx); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if scope := receipt.ChangeContainment; scope != nil {
		for index, part := range snapshot.parts {
			if err := part.snapshot.requireAutoContainmentAccess(ctx, part.access, scope.NodeIDs[index]); err != nil {
				return CrossProjectPlanScheduleApplyResult{}, crossProjectPlanScheduleUndoScopeError(err)
			}
		}
		if err := snapshot.loadChangeContainment(ctx, scope.Origin, scope.Direction); err != nil {
			return CrossProjectPlanScheduleApplyResult{}, crossProjectPlanScheduleUndoScopeError(err)
		}
	}
	if err := snapshot.prepareUndo(ctx, receipt.Plans); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	fence, err := snapshot.undoFence()
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if fence != receipt.Fence {
		return CrossProjectPlanScheduleApplyResult{}, staleCrossProjectPlanScheduleApplication()
	}
	result, _, err := snapshot.apply(ctx)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	body, err := json.Marshal(result)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE cross_project_plan_schedule_applications SET undo_result = $3, undone_at = now()
		WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID, applicationID, string(body)); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	return result, nil
}

func authorizeCrossProjectScheduleReceiptAnchor(ctx context.Context, tx *sql.Tx, actor Principal, applicationID string) (string, error) {
	var projectID string
	err := tx.QueryRowContext(ctx, `SELECT a.initiating_project_id FROM cross_project_plan_schedule_applications a
		JOIN project_members m ON (m.tenant_id,m.project_id,m.member_id)=(a.tenant_id,a.initiating_project_id,a.actor_member_id)
		WHERE (a.tenant_id,a.id,a.actor_member_id)=($1,$2,$3) AND m.role='admin'
		AND project_scope_is_active(a.tenant_id,a.initiating_project_id)`, actor.TenantID, applicationID, actor.MemberID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", missingCrossProjectScheduleApplication()
	}
	return projectID, err
}

func missingCrossProjectScheduleApplication() error {
	return missing("cross_project_plan_schedule_application_not_found", "找不到可撤回的联合排期应用")
}

func loadCrossProjectPlanScheduleApplication(ctx context.Context, tx *sql.Tx, actor Principal, applicationID, initiatingProjectID string) (crossProjectPlanScheduleApplicationReceipt, error) {
	var receipt crossProjectPlanScheduleApplicationReceipt
	var body []byte
	err := tx.QueryRowContext(ctx, `SELECT receipt FROM cross_project_plan_schedule_applications
		WHERE (tenant_id,id,actor_member_id,initiating_project_id)=($1,$2,$3,$4)`,
		actor.TenantID, applicationID, actor.MemberID, initiatingProjectID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, missingCrossProjectScheduleApplication()
	}
	if err != nil {
		return receipt, err
	}
	err = json.Unmarshal(body, &receipt)
	if err == nil && (len(receipt.Plans) == 0 || receipt.Plans[0].ProjectID != initiatingProjectID) {
		return receipt, errors.New("cross-project schedule receipt has an invalid initiating project")
	}
	if err == nil && receipt.ChangeContainment != nil && len(receipt.ChangeContainment.NodeIDs) != len(receipt.Plans) {
		return receipt, errors.New("cross-project schedule receipt has an invalid node authority scope")
	}
	return receipt, err
}

func loadCrossProjectPlanScheduleUndoResult(ctx context.Context, tx *sql.Tx, actor Principal, applicationID string) (*CrossProjectPlanScheduleApplyResult, error) {
	var body []byte
	err := tx.QueryRowContext(ctx, `SELECT undo_result FROM cross_project_plan_schedule_applications
		WHERE (tenant_id, id) = ($1, $2) FOR UPDATE`, actor.TenantID, applicationID).Scan(&body)
	if err != nil || len(body) == 0 {
		return nil, err
	}
	var result CrossProjectPlanScheduleApplyResult
	err = json.Unmarshal(body, &result)
	return &result, err
}

func (snapshot *crossProjectPlanScheduleSnapshot) prepareUndo(ctx context.Context, plans []crossProjectPlanScheduleAppliedPlan) error {
	for index, plan := range plans {
		part := &snapshot.parts[index]
		rows := indexBy(part.snapshot.rows, func(row RecordPlanRow) string { return row.ID })
		for _, change := range plan.Changes {
			row, found := rows[change.RowID]
			if !found {
				return staleCrossProjectPlanScheduleApplication()
			}
			if row.Kind == "task" && !row.CanEditTaskDependencies {
				return recordActionForbidden()
			}
			if change.PlannedDuration != nil && row.Kind == "node" {
				if err := part.snapshot.requireAutoContainmentAccess(ctx, part.access, []string{row.NodeID}); err != nil {
					return crossProjectPlanScheduleUndoScopeError(err)
				}
			}
			part.items = append(part.items, change.undoItem(row))
		}
	}
	return nil
}

func authorizeCrossProjectPlanScheduleUndoReplay(ctx context.Context, tx *sql.Tx, actor Principal, receipt crossProjectPlanScheduleApplicationReceipt) error {
	for index, plan := range receipt.Plans {
		access, err := loadRecordWriteAccess(ctx, tx, actor, plan.ProjectID)
		if err != nil {
			return err
		}
		// Recheck access to the receipt's original activities. The result remains
		// replayable even if later scheduling changes made its old graph obsolete.
		snapshot, flow, err := loadRecordPlanSchedulePartRows(ctx, access, plan.RecordID)
		if err != nil {
			return crossProjectPlanScheduleUndoScopeError(err)
		}
		if err := requireRecordPlanLivePublication(ctx, access, snapshot.root, flow); err != nil {
			return err
		}
		if scope := receipt.ChangeContainment; scope != nil {
			if err := snapshot.requireAutoContainmentAccess(ctx, access, scope.NodeIDs[index]); err != nil {
				return crossProjectPlanScheduleUndoScopeError(err)
			}
		}
		rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
		changed := make([]RecordPlanRow, 0, len(plan.Changes))
		for _, change := range plan.Changes {
			row, found := rows[change.RowID]
			if !found {
				return staleCrossProjectPlanScheduleApplication()
			}
			if change.PlannedDuration != nil && row.Kind == "node" {
				if err := snapshot.requireAutoContainmentAccess(ctx, access, []string{row.NodeID}); err != nil {
					return crossProjectPlanScheduleUndoScopeError(err)
				}
			}
			changed = append(changed, row)
		}
		if err := projectRecordPlanTaskEditAccess(ctx, access, changed, true); err != nil {
			return err
		}
		for _, row := range changed {
			if row.Kind == "task" && !row.CanEditTaskDependencies {
				return recordActionForbidden()
			}
		}
	}
	return nil
}

func crossProjectPlanScheduleUndoScopeError(err error) error {
	var domain *Error
	if errors.As(err, &domain) && (domain.Code == "record_plan_schedule_incomplete_scope" || domain.Code == "invalid_record_plan_schedule") {
		return staleCrossProjectPlanScheduleApplication()
	}
	return err
}

func staleCrossProjectPlanScheduleApplication() error {
	return conflict("stale_cross_project_plan_schedule_application", "排期、依赖或日历已更新，无法撤回这次联合排期")
}
