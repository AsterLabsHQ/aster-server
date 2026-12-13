package planning

import (
	"context"
	"database/sql"
	"slices"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

// DiscoverRecordPlanScheduleScope discovers the minimal complete local or joint schedule scope for recordID.
func (s *Service) DiscoverRecordPlanScheduleScope(ctx context.Context, actor planningbiz.Actor, projectID, recordID string) (planningbiz.RecordPlanScheduleScope, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if !configIdentifier.MatchString(projectID) || !validWorkItemID(recordID) {
		return planningbiz.RecordPlanScheduleScope{}, planningbiz.Invalid("invalid_record_plan_schedule", "请选择有效的排期计划根")
	}
	var result planningbiz.RecordPlanScheduleScope
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		txCtx, err := authorizeScheduleTopology(ctx, tx, actor, false)
		if err != nil {
			return err
		}
		snapshot, err := s.discoverRecordPlanScheduleSnapshot(txCtx, tx, actor,
			CrossProjectPlanReference{ProjectID: projectID, RecordID: recordID})
		if err != nil {
			return err
		}
		if err := snapshot.projectScopeRevisions(txCtx); err != nil {
			return err
		}
		result = planningbiz.RecordPlanScheduleScope{
			ScopeRevision:    snapshot.scopeRevision,
			Mode:             "local",
			CalendarRevision: snapshot.calendar.Revision,
			Plans:            make([]RecordPlanScheduleScopePlan, 0, len(snapshot.parts)),
		}
		for _, part := range snapshot.parts {
			if part.ref.ProjectID != projectID {
				result.Mode = "joint"
			}
			activities := make([]RecordPlanScheduleScopeActivity, 0, len(part.snapshot.rows))
			for _, row := range part.snapshot.rows {
				if row.ScheduleRevision.Valid() {
					activities = append(activities, RecordPlanScheduleScopeActivity{RowID: row.ID, ScheduleRevision: row.ScheduleRevision})
				}
			}
			result.Plans = append(result.Plans, RecordPlanScheduleScopePlan{
				CrossProjectPlanReference: part.ref,
				RecordRevision:            part.snapshot.root.Revision,
				PlanRevision:              part.snapshot.settings.Revision,
				ActivityCount:             len(part.snapshot.rows),
				Activities:                activities,
			})
		}
		if result.Mode == "local" && len(result.Plans) != 1 {
			return incompleteRecordPlanScheduleScope()
		}
		slices.SortFunc(result.Plans, func(a, b RecordPlanScheduleScopePlan) int {
			return compareCrossProjectPlanReferences(a.CrossProjectPlanReference, b.CrossProjectPlanReference)
		})
		return nil
	})
	return result, err
}

// Only complete, authorized scopes reach this point. Derive the proof before
// request-specific containment so discovery and an exact edit agree. Discovery
// can visit the graph from either end, while a request orders plans by ID.
func (snapshot *crossProjectPlanScheduleSnapshot) projectScopeRevisions(ctx context.Context) error {
	for _, part := range snapshot.parts {
		if err := part.snapshot.projectScheduleRevisions(ctx, part.access); err != nil {
			return err
		}
	}
	if len(snapshot.parts) < 2 {
		return nil
	}
	canonical := *snapshot
	canonical.parts = slices.Clone(snapshot.parts)
	slices.SortFunc(canonical.parts, func(a, b crossProjectPlanSchedulePart) int {
		return compareCrossProjectPlanReferences(a.ref, b.ref)
	})
	hash, err := canonical.previewHash(planningbiz.CrossProjectPlanScheduleInput{})
	if err != nil {
		return err
	}
	snapshot.scopeRevision = planningmodel.ScheduleRevision(hash)
	return nil
}
