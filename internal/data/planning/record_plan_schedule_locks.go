package planning

import (
	"context"
	"database/sql"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

type scheduleRecordLocks map[CrossProjectPlanReference]struct{}

func lockScheduleGraphForApply(ctx context.Context, tx *sql.Tx, tenantID string, projects ...string) error {
	_, err := tx.ExecContext(ctx, planningtx.ScheduleGraphReadLockSQL, tenantID, projects)
	return err
}

// lockScheduleRecordClosure discovers the candidate records under the project
// fences, locks their union in coordinate order, then shares the holiday region
// lock. Callers must reload the schedule snapshot and check it fits this closure.
func lockScheduleRecordClosure(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, plans []CrossProjectPlanReference) (scheduleRecordLocks, error) {
	candidates := make(scheduleRecordLocks, len(plans))
	for _, ref := range plans {
		access := planAccess{tx: tx, actor: actor, projectID: ref.ProjectID, admin: true}
		if err := access.requireRecordVisibility(ctx, ref.RecordID, true); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, sqlCompleteRecordPlanScheduleTree,
			actor.TenantID(), ref.ProjectID, ref.RecordID, planningmodel.MaxRecordPlanDescendants+2)
		tree, err := scanRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return nil, err
		}
		if len(tree) > planningmodel.MaxRecordPlanDescendants+1 {
			return nil, incompleteRecordPlanScheduleScope()
		}
		for _, id := range tree {
			candidates[CrossProjectPlanReference{ProjectID: ref.ProjectID, RecordID: id}] = struct{}{}
		}
	}
	if len(candidates) > maxRecordPlanScheduleRows+len(plans) {
		return nil, planningbiz.Invalid("invalid_record_plan_schedule", "排期的活动数量超出上限")
	}
	return lockScheduleRecords(ctx, tx, actor.TenantID(), candidates)
}

// lockRecordPlanSchedule locks the rows of one plan that the command may use. A
// caller with a partial view never waits for a row that they cannot see.
func lockRecordPlanSchedule(ctx context.Context, access planAccess, recordID string) (scheduleRecordLocks, error) {
	if !access.visibleOnly {
		return lockScheduleRecordClosure(ctx, access.tx, access.actor, []CrossProjectPlanReference{{ProjectID: access.projectID, RecordID: recordID}})
	}
	if err := access.checkRecordVisibility(ctx, recordID, recordReadLifecycle(true)); err != nil {
		return nil, err
	}
	rows, truncated, err := selectRecordPlanRows(ctx, access, recordID)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, incompleteRecordPlanScheduleScope()
	}
	candidates := make(scheduleRecordLocks, len(rows))
	for _, row := range rows {
		candidates[CrossProjectPlanReference{ProjectID: access.projectID, RecordID: row.RecordID}] = struct{}{}
	}
	return lockScheduleRecords(ctx, access.tx, access.tenantID(), candidates)
}

func lockScheduleRecords(ctx context.Context, tx *sql.Tx, tenantID string, candidates scheduleRecordLocks) (scheduleRecordLocks, error) {
	projectIDs, recordIDs := make([]string, 0, len(candidates)), make([]string, 0, len(candidates))
	for ref := range candidates {
		projectIDs, recordIDs = append(projectIDs, ref.ProjectID), append(recordIDs, ref.RecordID)
	}
	query, err := tx.QueryContext(ctx, `SELECT r.project_id, r.id
		FROM unnest($2::text[], $3::uuid[]) AS coordinate(project_id, id)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, coordinate.project_id, coordinate.id)
		ORDER BY r.project_id COLLATE "C", r.id FOR NO KEY UPDATE OF r`,
		tenantID, projectIDs, recordIDs)
	refs, err := scanRows(query, err, func(row scanner) (CrossProjectPlanReference, error) {
		var ref CrossProjectPlanReference
		err := row.Scan(&ref.ProjectID, &ref.RecordID)
		return ref, err
	})
	if err != nil {
		return nil, err
	}
	if err := lockScheduleHolidayRegion(ctx, tx, tenantID); err != nil {
		return nil, err
	}
	locked := make(scheduleRecordLocks, len(refs))
	for _, ref := range refs {
		locked[ref] = struct{}{}
	}
	return locked, nil
}

func (locked scheduleRecordLocks) covers(projectID string, snapshot recordPlanScheduleSnapshot) bool {
	if _, found := locked[CrossProjectPlanReference{ProjectID: projectID, RecordID: snapshot.root.ID}]; !found {
		return false
	}
	for _, row := range snapshot.rows {
		if _, found := locked[CrossProjectPlanReference{ProjectID: projectID, RecordID: row.RecordID}]; !found {
			return false
		}
	}
	return true
}

func (locked scheduleRecordLocks) coversCrossProject(snapshot crossProjectPlanScheduleSnapshot) bool {
	for _, part := range snapshot.parts {
		if !locked.covers(part.ref.ProjectID, part.snapshot) {
			return false
		}
	}
	return true
}
