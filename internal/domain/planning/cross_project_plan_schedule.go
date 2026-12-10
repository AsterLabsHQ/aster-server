package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"slices"

	"ones.local/backend/internal/planningkit"
)

// PreviewCrossProjectPlanSchedule computes a deterministic joint schedule preview across 2-8 linked plans.
func (s *Service) PreviewCrossProjectPlanSchedule(ctx context.Context, actor Actor, input CrossProjectPlanScheduleInput) (CrossProjectPlanSchedulePreview, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
	input, projects, err := normalizeCrossProjectPlanScheduleInput(input)
	if err != nil {
		return CrossProjectPlanSchedulePreview{}, err
	}
	var result CrossProjectPlanSchedulePreview
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		txCtx, err := authorizeScheduleTopology(ctx, tx, actor, false)
		if err != nil {
			return err
		}
		revisions, err := completeScheduleProjectRevisions(txCtx, tx, actor, projects, false)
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
		result = CrossProjectPlanSchedulePreview{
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
func (s *Service) ApplyCrossProjectPlanSchedule(ctx context.Context, actor Actor, input ApplyCrossProjectPlanScheduleInput) (CrossProjectPlanScheduleApplyResult, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
	request, projects, err := normalizeCrossProjectPlanScheduleInput(input.CrossProjectPlanScheduleInput)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	hash, err := hex.DecodeString(input.PreviewHash)
	if err != nil || len(hash) != sha256.Size || hex.EncodeToString(hash) != input.PreviewHash {
		return CrossProjectPlanScheduleApplyResult{}, invalid("invalid_cross_project_plan_schedule_preview", "须提供有效的跨项目排期预览标识")
	}
	var result CrossProjectPlanScheduleApplyResult
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		txCtx, err := authorizeScheduleTopology(ctx, tx, actor, true)
		if err != nil {
			return err
		}
		revisions, err := completeScheduleProjectRevisions(txCtx, tx, actor, projects, true)
		if err != nil {
			return err
		}
		snapshot, err := s.loadCrossProjectPlanScheduleSnapshot(txCtx, tx, actor, revisions, request.Plans, true)
		if err != nil {
			return err
		}
		if err := snapshot.requirePlanPublication(txCtx); err != nil {
			return err
		}
		if err := snapshot.loadRequestedChangeContainment(txCtx, request); err != nil {
			return err
		}
		currentHash, err := snapshot.previewHash(request)
		if err != nil {
			return err
		}
		if currentHash != input.PreviewHash {
			return conflict("stale_cross_project_plan_schedule_preview", "跨项目排期预览已失效，请重新预览后再提交")
		}
		if err := snapshot.plan(txCtx, request); err != nil {
			return err
		}
		if err := snapshot.validateMilestoneTaskDates(txCtx); err != nil {
			return err
		}
		var changes []crossProjectPlanScheduleAppliedPlan
		result, changes, err = snapshot.apply(txCtx)
		if err != nil {
			return err
		}
		if result.ChangedCount > 0 {
			postApply, err := s.loadCrossProjectPlanScheduleSnapshot(txCtx, tx, actor, revisions, request.Plans, true)
			if err != nil {
				return err
			}
			if scope := snapshot.changeContainment; scope != nil {
				if err := postApply.loadChangeContainment(txCtx, scope.Origin, scope.Direction); err != nil {
					return err
				}
			}
			result.ApplicationID, err = saveCrossProjectPlanScheduleApplication(txCtx, tx, actor, request.Plans[0].ProjectID, postApply, changes)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return result, err
}

func (snapshot crossProjectPlanScheduleSnapshot) requirePlanPublication(ctx context.Context) error {
	for _, part := range snapshot.parts {
		if err := requireRecordPlanLivePublication(ctx, part.access, part.snapshot.root, part.snapshot.scheduleFlow); err != nil {
			return err
		}
	}
	return nil
}

func (snapshot crossProjectPlanScheduleSnapshot) apply(ctx context.Context) (CrossProjectPlanScheduleApplyResult, []crossProjectPlanScheduleAppliedPlan, error) {
	result := CrossProjectPlanScheduleApplyResult{
		CalendarRevision: snapshot.calendar.Revision,
		Plans:            make([]CrossProjectPlanSchedulePlanResult, 0, len(snapshot.parts)),
	}
	changes := make([]crossProjectPlanScheduleAppliedPlan, 0, len(snapshot.parts))
	for _, part := range snapshot.parts {
		applied, err := applyRecordPlanSchedule(ctx, part.access, part.configRevision, part.snapshot, part.items)
		if err != nil {
			return CrossProjectPlanScheduleApplyResult{}, nil, err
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

func normalizeCrossProjectPlanScheduleInput(input CrossProjectPlanScheduleInput) (CrossProjectPlanScheduleInput, []string, error) {
	if len(input.Plans) < 2 || len(input.Plans) > planningkit.MaxCrossProjectSchedulePlans ||
		(input.Direction != "forward" && input.Direction != "backward") {
		return CrossProjectPlanScheduleInput{}, nil, invalid("invalid_cross_project_plan_schedule", "须选择 2 至 8 个计划并指定正排或倒排")
	}
	ordered, projects, plans, err := orderCrossProjectPlanReferences(input.Plans, "invalid_cross_project_plan_schedule")
	if err != nil {
		return CrossProjectPlanScheduleInput{}, nil, err
	}
	input.Plans = ordered
	if input.Change != nil {
		change, err := normalizeCrossProjectPlanScheduleChange(input, plans)
		if err != nil {
			return CrossProjectPlanScheduleInput{}, nil, err
		}
		input.Change = &change
		return input, projects, nil
	}
	if input.AnchorDate == "" || !validScheduleDate(input.AnchorDate) {
		return CrossProjectPlanScheduleInput{}, nil, invalid("invalid_cross_project_plan_schedule", "须填写有效的排期基准日期")
	}
	if len(input.Durations)+len(input.Fixed) > maxRecordPlanScheduleRows {
		return CrossProjectPlanScheduleInput{}, nil, invalid("invalid_cross_project_plan_schedule", "排期设置超出活动数量上限")
	}
	seen := make(map[CrossProjectPlanEndpoint]bool, len(input.Durations)+len(input.Fixed))
	validateActivity := func(endpoint CrossProjectPlanEndpoint) bool {
		ref := CrossProjectPlanReference{ProjectID: endpoint.ProjectID, RecordID: endpoint.RootRecordID}
		_, valid := planningkit.ParseActivityEndpoint(endpoint.ActivityID)
		if !plans[ref] || !valid || seen[endpoint] {
			return false
		}
		seen[endpoint] = true
		return true
	}
	for _, duration := range input.Durations {
		if duration.Workdays < 1 || duration.Workdays > maxRecordPlanWorkdays || !validateActivity(duration.CrossProjectPlanEndpoint) {
			return CrossProjectPlanScheduleInput{}, nil, invalid("invalid_cross_project_plan_schedule", "工期须属于所选计划中的唯一活动，并为 1 至 366 个工作日")
		}
	}
	for _, endpoint := range input.Fixed {
		if !validateActivity(endpoint) {
			return CrossProjectPlanScheduleInput{}, nil, invalid("invalid_cross_project_plan_schedule", "固定日期须属于所选计划中的唯一活动，且不可同时设定工期")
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

func normalizeCrossProjectPlanScheduleChange(input CrossProjectPlanScheduleInput, plans map[CrossProjectPlanReference]bool) (CrossProjectPlanScheduleChange, error) {
	change := *input.Change
	origin, valid := planningkit.ParseActivityEndpoint(change.ActivityID)
	if !valid || !plans[crossProjectPlanReference(change.CrossProjectPlanEndpoint)] ||
		input.AnchorDate != "" || len(input.Durations) != 0 || len(input.Fixed) != 0 {
		return CrossProjectPlanScheduleChange{}, invalid("invalid_cross_project_plan_schedule", "单项调整须指定所选计划中的活动，且不能混用全表参数")
	}
	if len(change.Keep) > maxRecordPlanScheduleRows-1 {
		return CrossProjectPlanScheduleChange{}, invalid("invalid_cross_project_plan_schedule", "保留日期的活动超出数量上限")
	}
	change.Keep = append([]CrossProjectPlanEndpoint(nil), change.Keep...)
	slices.SortFunc(change.Keep, compareCrossProjectPlanEndpoints)
	for index, endpoint := range change.Keep {
		_, valid := planningkit.ParseActivityEndpoint(endpoint.ActivityID)
		if !valid || !plans[crossProjectPlanReference(endpoint)] || endpoint == change.CrossProjectPlanEndpoint ||
			(index > 0 && endpoint == change.Keep[index-1]) {
			return CrossProjectPlanScheduleChange{}, invalid("invalid_cross_project_plan_schedule", "保留日期须引用所选计划中与发起活动不同且不重复的任务或流程节点")
		}
	}
	local := crossProjectScheduleChangeToLocal(change, change.ActivityID)
	if err := normalizeRecordPlanChangeOrigin(&local, origin); err != nil {
		return CrossProjectPlanScheduleChange{}, err
	}
	if local.Workdays != nil {
		workdays := *local.Workdays
		change.Workdays = &workdays
	}
	change.Schedule = local.Schedule
	change.PlannedDuration = local.PlannedDuration
	change.ExpectedRecordRevision = local.ExpectedRecordRevision
	change.ExpectedPlanRevision = local.ExpectedPlanRevision
	return change, nil
}

func crossProjectScheduleChangeToLocal(change CrossProjectPlanScheduleChange, rowID string) RecordPlanScheduleChange {
	return RecordPlanScheduleChange{
		RowID: rowID, Date: change.Date, Workdays: change.Workdays, Schedule: change.Schedule,
		PlannedDuration:        change.PlannedDuration,
		ExpectedRecordRevision: change.ExpectedRecordRevision, ExpectedPlanRevision: change.ExpectedPlanRevision,
	}
}
