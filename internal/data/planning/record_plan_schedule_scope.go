package planning

import (
	"context"
	"database/sql"
	"slices"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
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
		result = planningbiz.RecordPlanScheduleScope{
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
				if row.RecordRevision > 0 {
					activities = append(activities, RecordPlanScheduleScopeActivity{RowID: row.ID, RecordRevision: row.RecordRevision})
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
