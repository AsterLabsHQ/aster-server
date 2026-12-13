package planning

import (
	"context"
	"database/sql"
	"slices"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

// PreviewCrossProjectPlanSchedule computes a deterministic joint schedule preview across 2-8 linked plans.
func (s *Service) PreviewCrossProjectPlanSchedule(ctx context.Context, actor planningbiz.Actor, input planningbiz.CrossProjectPlanScheduleInput) (planningbiz.CrossProjectPlanSchedulePreview, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	input, projects, err := normalizeCrossProjectPlanScheduleInput(input)
	if err != nil {
		return planningbiz.CrossProjectPlanSchedulePreview{}, err
	}
	var result planningbiz.CrossProjectPlanSchedulePreview
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		txCtx, err := authorizeScheduleTopology(ctx, tx, actor, false)
		if err != nil {
			return err
		}
		revisions, err := completeScheduleProjectRevisions(txCtx, tx, actor, projects, scheduleProjectRead)
		if err != nil {
			return err
		}
		snapshot, err := s.loadCrossProjectPlanScheduleSnapshot(txCtx, tx, actor, revisions, input.Plans, false)
		if err != nil {
			return err
		}
		if err := snapshot.loadRequestedChangeContainment(txCtx, input); err != nil {
			return err
		}
		hash, err := snapshot.previewHash(input)
		if err != nil {
			return err
		}
		if err := snapshot.plan(txCtx, input); err != nil {
			return err
		}
		if err := snapshot.validateMilestoneTaskDates(txCtx); err != nil {
			return err
		}
		result = planningbiz.CrossProjectPlanSchedulePreview{
			PreviewHash: hash, CalendarRevision: snapshot.calendar.Revision,
			Plans: make([]CrossProjectPlanSchedulePlanPreview, 0, len(snapshot.parts)),
		}
		for _, part := range snapshot.parts {
			result.Plans = append(result.Plans, CrossProjectPlanSchedulePlanPreview{
				ProjectID: part.ref.ProjectID, RecordID: part.ref.RecordID,
				RecordRevision: part.snapshot.root.Revision, PlanRevision: part.snapshot.settings.Revision,
				Items: snapshot.previewItems(part.items),
			})
		}
		return nil
	})
	return result, err
}

// ApplyCrossProjectPlanSchedule verifies the preview hash, applies joint schedule changes, and persists an undo receipt.
func (snapshot crossProjectPlanScheduleSnapshot) requirePlanPublication(ctx context.Context) error {
	for _, part := range snapshot.parts {
		if err := requireRecordPlanLivePublication(ctx, part.access, part.snapshot.root, part.snapshot.scheduleFlow); err != nil {
			return err
		}
	}
	return nil
}

func (snapshot crossProjectPlanScheduleSnapshot) apply(ctx context.Context) (planningbiz.CrossProjectPlanScheduleApplyResult, []crossProjectPlanScheduleAppliedPlan, error) {
	result := planningbiz.CrossProjectPlanScheduleApplyResult{
		CalendarRevision: snapshot.calendar.Revision,
		Plans:            make([]CrossProjectPlanSchedulePlanResult, 0, len(snapshot.parts)),
	}
	changes := make([]crossProjectPlanScheduleAppliedPlan, 0, len(snapshot.parts))
	for _, part := range snapshot.parts {
		applied, err := applyRecordPlanSchedule(ctx, part.access, part.configRevision, part.snapshot, part.items)
		if err != nil {
			return planningbiz.CrossProjectPlanScheduleApplyResult{}, nil, err
		}
		changes = append(changes, crossProjectPlanScheduleAppliedPlan{CrossProjectPlanReference: part.ref, Changes: applied.changes})
		result.ChangedCount += applied.ChangedCount
		result.Plans = append(result.Plans, CrossProjectPlanSchedulePlanResult{
			ProjectID: part.ref.ProjectID, RecordID: part.ref.RecordID,
			RecordRevision: applied.RecordRevision, PlanRevision: applied.PlanRevision, ChangedCount: applied.ChangedCount,
		})
	}
	return result, changes, nil
}

func normalizeCrossProjectPlanScheduleInput(input planningbiz.CrossProjectPlanScheduleInput) (planningbiz.CrossProjectPlanScheduleInput, []string, error) {
	if len(input.Plans) < 2 || len(input.Plans) > planningmodel.MaxCrossProjectSchedulePlans ||
		(input.Direction != "forward" && input.Direction != "backward") {
		return planningbiz.CrossProjectPlanScheduleInput{}, nil, planningbiz.Invalid("invalid_cross_project_plan_schedule", "须选择 2 至 8 个计划并指定正排或倒排")
	}
	ordered, projects, plans, err := orderCrossProjectPlanReferences(input.Plans, "invalid_cross_project_plan_schedule")
	if err != nil {
		return planningbiz.CrossProjectPlanScheduleInput{}, nil, err
	}
	input.Plans = ordered
	if input.Change != nil {
		change, err := normalizeCrossProjectPlanScheduleChange(input, plans)
		if err != nil {
			return planningbiz.CrossProjectPlanScheduleInput{}, nil, err
		}
		input.Change = &change
		return input, projects, nil
	}
	if input.AnchorDate == "" || !planningbiz.ValidScheduleDate(input.AnchorDate) {
		return planningbiz.CrossProjectPlanScheduleInput{}, nil, planningbiz.Invalid("invalid_cross_project_plan_schedule", "须填写有效的排期基准日期")
	}
	if len(input.Durations)+len(input.Fixed) > maxRecordPlanScheduleRows {
		return planningbiz.CrossProjectPlanScheduleInput{}, nil, planningbiz.Invalid("invalid_cross_project_plan_schedule", "排期设置超出活动数量上限")
	}
	seen := make(map[CrossProjectPlanEndpoint]bool, len(input.Durations)+len(input.Fixed))
	validateActivity := func(endpoint CrossProjectPlanEndpoint) bool {
		ref := CrossProjectPlanReference{ProjectID: endpoint.ProjectID, RecordID: endpoint.RootRecordID}
		_, valid := planningmodel.ParseActivityEndpoint(endpoint.ActivityID)
		if !plans[ref] || !valid || seen[endpoint] {
			return false
		}
		seen[endpoint] = true
		return true
	}
	for _, duration := range input.Durations {
		if duration.Workdays < 1 || duration.Workdays > maxRecordPlanWorkdays || !validateActivity(duration.CrossProjectPlanEndpoint) {
			return planningbiz.CrossProjectPlanScheduleInput{}, nil, planningbiz.Invalid("invalid_cross_project_plan_schedule", "工期须属于所选计划中的唯一活动，并为 1 至 366 个工作日")
		}
	}
	for _, endpoint := range input.Fixed {
		if !validateActivity(endpoint) {
			return planningbiz.CrossProjectPlanScheduleInput{}, nil, planningbiz.Invalid("invalid_cross_project_plan_schedule", "固定日期须属于所选计划中的唯一活动，且不可同时设定工期")
		}
	}
	input.Durations = append([]CrossProjectPlanScheduleDuration(nil), input.Durations...)
	input.Fixed = append([]CrossProjectPlanEndpoint(nil), input.Fixed...)
	slices.SortFunc(input.Durations, func(a, b CrossProjectPlanScheduleDuration) int {
		return compareCrossProjectPlanEndpoints(a.CrossProjectPlanEndpoint, b.CrossProjectPlanEndpoint)
	})
	slices.SortFunc(input.Fixed, compareCrossProjectPlanEndpoints)
	return input, projects, nil
}

func normalizeCrossProjectPlanScheduleChange(input planningbiz.CrossProjectPlanScheduleInput, plans map[CrossProjectPlanReference]bool) (CrossProjectPlanScheduleChange, error) {
	change := *input.Change
	_, valid := planningmodel.ParseActivityEndpoint(change.ActivityID)
	if !valid || !plans[crossProjectPlanReference(change.CrossProjectPlanEndpoint)] ||
		input.AnchorDate != "" || len(input.Durations) != 0 || len(input.Fixed) != 0 {
		return CrossProjectPlanScheduleChange{}, planningbiz.Invalid("invalid_cross_project_plan_schedule", "单项调整须指定所选计划中的活动，且不能混用全表参数")
	}
	if len(change.Keep) > maxRecordPlanScheduleRows-1 {
		return CrossProjectPlanScheduleChange{}, planningbiz.Invalid("invalid_cross_project_plan_schedule", "保留日期的活动超出数量上限")
	}
	change.Keep = append([]CrossProjectPlanEndpoint(nil), change.Keep...)
	slices.SortFunc(change.Keep, compareCrossProjectPlanEndpoints)
	for index, endpoint := range change.Keep {
		_, valid := planningmodel.ParseActivityEndpoint(endpoint.ActivityID)
		if !valid || !plans[crossProjectPlanReference(endpoint)] || endpoint == change.CrossProjectPlanEndpoint ||
			(index > 0 && endpoint == change.Keep[index-1]) {
			return CrossProjectPlanScheduleChange{}, planningbiz.Invalid("invalid_cross_project_plan_schedule", "保留日期须引用所选计划中与发起活动不同且不重复的任务或流程节点")
		}
	}
	if (change.Schedule != nil && !change.ExpectedScopeRevision.Valid()) ||
		(change.Schedule == nil && change.ExpectedScopeRevision != "") {
		return CrossProjectPlanScheduleChange{}, planningbiz.Invalid("invalid_cross_project_plan_schedule", "仅精确联合排期须提供完整范围凭据")
	}
	local := crossProjectScheduleChangeToLocal(change, change.ActivityID)
	if err := normalizeRecordPlanChangeOrigin(&local); err != nil {
		return CrossProjectPlanScheduleChange{}, err
	}
	if local.Workdays != nil {
		workdays := *local.Workdays
		change.Workdays = &workdays
	}
	change.Schedule = local.Schedule
	change.PlannedDuration = local.PlannedDuration
	return change, nil
}

func crossProjectScheduleChangeToLocal(change CrossProjectPlanScheduleChange, rowID string) RecordPlanScheduleChange {
	return RecordPlanScheduleChange{
		RowID: rowID, Date: change.Date, Workdays: change.Workdays, Schedule: change.Schedule,
		PlannedDuration:          change.PlannedDuration,
		ExpectedScheduleRevision: change.ExpectedScheduleRevision,
	}
}
