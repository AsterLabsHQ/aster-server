package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"slices"
)

const maxCrossProjectSchedulePlans = 8

type CrossProjectPlanReference struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type CrossProjectPlanScheduleDuration struct {
	CrossProjectPlanEndpoint
	Workdays int `json:"workdays"`
}

type CrossProjectPlanScheduleChange struct {
	CrossProjectPlanEndpoint
	Date                   string                     `json:"date,omitempty"`
	Workdays               *int                       `json:"workdays,omitempty"`
	PlannedDuration        *RecordPlanPlannedDuration `json:"plannedDuration,omitempty"`
	Schedule               *Schedule                  `json:"schedule,omitempty"`
	ExpectedRecordRevision *int64                     `json:"expectedRecordRevision,omitempty"`
	ExpectedPlanRevision   *int64                     `json:"expectedPlanRevision,omitempty"`
	Keep                   []CrossProjectPlanEndpoint `json:"keep,omitempty"`
}

type CrossProjectPlanScheduleInput struct {
	Plans []CrossProjectPlanReference `json:"plans"`
	// Older undo receipts include the empty anchor date in their fingerprint.
	AnchorDate string                             `json:"anchorDate"`
	Direction  string                             `json:"direction"`
	Durations  []CrossProjectPlanScheduleDuration `json:"durations,omitempty"`
	Fixed      []CrossProjectPlanEndpoint         `json:"fixed,omitempty"`
	Change     *CrossProjectPlanScheduleChange    `json:"change,omitempty"`
}

type CrossProjectPlanSchedulePreview struct {
	PreviewHash      string                                `json:"previewHash"`
	CalendarRevision int64                                 `json:"calendarRevision"`
	Plans            []CrossProjectPlanSchedulePlanPreview `json:"plans"`
}

type CrossProjectPlanSchedulePlanPreview struct {
	ProjectID      string                         `json:"projectId"`
	RecordID       string                         `json:"recordId"`
	RecordRevision int64                          `json:"recordRevision"`
	PlanRevision   int64                          `json:"planRevision"`
	Items          []CrossProjectPlanScheduleItem `json:"items"`
}

type CrossProjectPlanScheduleItem struct {
	RecordPlanScheduleItem
	RelatedActivities []CrossProjectPlanEndpoint `json:"relatedActivities,omitempty"`
}

type ApplyCrossProjectPlanScheduleInput struct {
	CrossProjectPlanScheduleInput
	PreviewHash string `json:"previewHash"`
}

type CrossProjectPlanScheduleApplyResult struct {
	CalendarRevision int64                                `json:"calendarRevision"`
	ChangedCount     int                                  `json:"changedCount"`
	Plans            []CrossProjectPlanSchedulePlanResult `json:"plans"`
	ApplicationID    string                               `json:"applicationId,omitempty"`
}

type CrossProjectPlanSchedulePlanResult struct {
	ProjectID      string `json:"projectId"`
	RecordID       string `json:"recordId"`
	RecordRevision int64  `json:"recordRevision"`
	PlanRevision   int64  `json:"planRevision"`
	ChangedCount   int    `json:"changedCount"`
}

func (s *Store) PreviewCrossProjectPlanSchedule(ctx context.Context, actor Principal, input CrossProjectPlanScheduleInput) (CrossProjectPlanSchedulePreview, error) {
	input, projects, err := normalizeCrossProjectPlanScheduleInput(input)
	if err != nil {
		return CrossProjectPlanSchedulePreview{}, err
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return CrossProjectPlanSchedulePreview{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossProjectPlanSchedulePreview{}, err
	}
	defer tx.Rollback()
	revisions := make(map[string]int64, len(projects))
	for _, projectID := range projects {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return CrossProjectPlanSchedulePreview{}, err
		}
		if revision == 0 {
			return CrossProjectPlanSchedulePreview{}, conflict("project_unpublished", "项目配置尚未发布")
		}
		revisions[projectID] = revision
	}
	snapshot, err := loadCrossProjectPlanScheduleSnapshot(ctx, tx, actor, revisions, input.Plans, false)
	if err != nil {
		return CrossProjectPlanSchedulePreview{}, err
	}
	if err := snapshot.loadRequestedChangeContainment(ctx, input); err != nil {
		return CrossProjectPlanSchedulePreview{}, err
	}
	hash, err := snapshot.previewHash(input)
	if err != nil {
		return CrossProjectPlanSchedulePreview{}, err
	}
	if err := snapshot.plan(ctx, input); err != nil {
		return CrossProjectPlanSchedulePreview{}, err
	}
	if err := snapshot.validateMilestoneTaskDates(ctx); err != nil {
		return CrossProjectPlanSchedulePreview{}, err
	}
	result := CrossProjectPlanSchedulePreview{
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
	return result, tx.Commit()
}

func (s *Store) ApplyCrossProjectPlanSchedule(ctx context.Context, actor Principal, input ApplyCrossProjectPlanScheduleInput) (CrossProjectPlanScheduleApplyResult, error) {
	request, projects, err := normalizeCrossProjectPlanScheduleInput(input.CrossProjectPlanScheduleInput)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	hash, err := hex.DecodeString(input.PreviewHash)
	if err != nil || len(hash) != sha256.Size || hex.EncodeToString(hash) != input.PreviewHash {
		return CrossProjectPlanScheduleApplyResult{}, invalid("invalid_cross_project_plan_schedule_preview", "须提供有效的跨项目排期预览标识")
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return CrossProjectPlanScheduleApplyResult{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	defer tx.Rollback()
	revisions, err := lockCrossProjectWriteProjects(ctx, tx, actor, projects)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	snapshot, err := loadCrossProjectPlanScheduleSnapshot(ctx, tx, actor, revisions, request.Plans, true)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if err := snapshot.requirePlanPublication(ctx); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if err := snapshot.loadRequestedChangeContainment(ctx, request); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	currentHash, err := snapshot.previewHash(request)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if currentHash != input.PreviewHash {
		return CrossProjectPlanScheduleApplyResult{}, conflict("stale_cross_project_plan_schedule_preview", "跨项目排期预览已失效，请重新预览后再提交")
	}
	if err := snapshot.plan(ctx, request); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if err := snapshot.validateMilestoneTaskDates(ctx); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	result, changes, err := snapshot.apply(ctx)
	if err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	if result.ChangedCount > 0 {
		postApply, err := loadCrossProjectPlanScheduleSnapshot(ctx, tx, actor, revisions, request.Plans, true)
		if err != nil {
			return CrossProjectPlanScheduleApplyResult{}, err
		}
		if scope := snapshot.changeContainment; scope != nil {
			if err := postApply.loadChangeContainment(ctx, scope.Origin, scope.Direction); err != nil {
				return CrossProjectPlanScheduleApplyResult{}, err
			}
		}
		result.ApplicationID, err = saveCrossProjectPlanScheduleApplication(ctx, tx, actor, postApply, changes)
		if err != nil {
			return CrossProjectPlanScheduleApplyResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return CrossProjectPlanScheduleApplyResult{}, err
	}
	return result, nil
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
	if len(input.Plans) < 2 || len(input.Plans) > maxCrossProjectSchedulePlans ||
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
		_, valid := parsePlanActivityEndpoint(endpoint.ActivityID)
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

func orderCrossProjectPlanReferences(references []CrossProjectPlanReference, errorCode string) ([]CrossProjectPlanReference, []string, map[CrossProjectPlanReference]bool, error) {
	ordered := slices.Clone(references)
	slices.SortFunc(ordered, compareCrossProjectPlanReferences)
	plans := make(map[CrossProjectPlanReference]bool, len(ordered))
	projects := make([]string, 0, len(ordered))
	for _, plan := range ordered {
		if !configIdentifier.MatchString(plan.ProjectID) || !ValidWorkItemID(plan.RecordID) || plans[plan] {
			return nil, nil, nil, invalid(errorCode, "计划的项目和根工作项标识须有效且不重复")
		}
		plans[plan] = true
		if len(projects) == 0 || projects[len(projects)-1] != plan.ProjectID {
			projects = append(projects, plan.ProjectID)
		}
	}
	if len(projects) < 2 {
		return nil, nil, nil, invalid(errorCode, "计划须至少来自两个项目")
	}
	return ordered, projects, plans, nil
}

func normalizeCrossProjectPlanScheduleChange(input CrossProjectPlanScheduleInput, plans map[CrossProjectPlanReference]bool) (CrossProjectPlanScheduleChange, error) {
	change := *input.Change
	origin, valid := parsePlanActivityEndpoint(change.ActivityID)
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
		_, valid := parsePlanActivityEndpoint(endpoint.ActivityID)
		if !valid || !plans[crossProjectPlanReference(endpoint)] || endpoint == change.CrossProjectPlanEndpoint ||
			(index > 0 && endpoint == change.Keep[index-1]) {
			return CrossProjectPlanScheduleChange{}, invalid("invalid_cross_project_plan_schedule", "保留日期须引用所选计划中与发起活动不同且不重复的任务或流程节点")
		}
	}
	local := change.recordPlanChange(change.ActivityID)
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

func (change CrossProjectPlanScheduleChange) recordPlanChange(rowID string) RecordPlanScheduleChange {
	return RecordPlanScheduleChange{
		RowID: rowID, Date: change.Date, Workdays: change.Workdays, Schedule: change.Schedule,
		PlannedDuration:        change.PlannedDuration,
		ExpectedRecordRevision: change.ExpectedRecordRevision, ExpectedPlanRevision: change.ExpectedPlanRevision,
	}
}

func crossProjectPlanReference(endpoint CrossProjectPlanEndpoint) CrossProjectPlanReference {
	return CrossProjectPlanReference{ProjectID: endpoint.ProjectID, RecordID: endpoint.RootRecordID}
}

func compareCrossProjectPlanReferences(a, b CrossProjectPlanReference) int {
	return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.RecordID, b.RecordID))
}

func compareCrossProjectPlanEndpoints(a, b CrossProjectPlanEndpoint) int {
	return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.RootRecordID, b.RootRecordID), cmp.Compare(a.ActivityID, b.ActivityID))
}
