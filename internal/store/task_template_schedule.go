package store

import (
	"context"
	"database/sql"
	"time"
)

type TaskTemplateScheduleInput struct {
	AnchorDate        string `json:"anchorDate"`
	ScheduleDirection string `json:"scheduleDirection"`
}

type TaskTemplateScheduleItem struct {
	ItemID      string   `json:"itemId"`
	Title       string   `json:"title"`
	OwnerNodeID string   `json:"ownerNodeId,omitempty"`
	Schedule    Schedule `json:"schedule"`
}

type TaskTemplateSchedulePreview struct {
	ConfigRevision   int64                      `json:"configRevision"`
	CalendarRevision int64                      `json:"calendarRevision"`
	Items            []TaskTemplateScheduleItem `json:"items"`
}

func validateTaskTemplateScheduleOptions(date, direction string, revision *int64) error {
	if !validScheduleDate(date) {
		return invalid("invalid_schedule_date", "排期日期须为有效的 YYYY-MM-DD 日期")
	}
	switch direction {
	case "":
		if revision != nil {
			return invalid("invalid_task_template_schedule", "指定日历修订号时须选择自动排期方向")
		}
	case "forward", "backward":
		if date == "" {
			return invalid("invalid_task_template_schedule", "自动排期须指定基准日期")
		}
	default:
		return invalid("invalid_task_template_schedule", "自动排期方向须为正排或倒排")
	}
	if revision != nil && *revision < 0 {
		return invalid("invalid_revision", "预期工作日日历修订号须为非负整数")
	}
	return nil
}

func (s *Store) PreviewTaskTemplateSchedule(ctx context.Context, actor Principal, projectID, recordID, templateID string, input TaskTemplateScheduleInput) (TaskTemplateSchedulePreview, error) {
	if input.ScheduleDirection == "" {
		return TaskTemplateSchedulePreview{}, invalid("invalid_task_template_schedule", "请选择自动排期方向")
	}
	if err := validateTaskTemplateScheduleOptions(input.AnchorDate, input.ScheduleDirection, nil); err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	defer tx.Rollback()
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	if revision == 0 {
		return TaskTemplateSchedulePreview{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	parent, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	templates, err := loadVisibleTaskTemplates(ctx, tx, actor, projectID, revision)
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	template, found := indexBy(templates, func(item TaskTemplate) string { return item.ID })[templateID]
	if !found {
		return TaskTemplateSchedulePreview{}, taskTemplateNotFound()
	}
	if template.ParentTypeID != parent.TypeID {
		return TaskTemplateSchedulePreview{}, invalid("task_template_parent_type", "此任务模板不适用于该工作项类型")
	}
	if template.changesParentPlan() {
		if _, err := authorizePlanTopology(ctx, tx, actor, false); err != nil {
			return TaskTemplateSchedulePreview{}, err
		}
	}
	if err := validateTaskTemplateParentWorkflow(ctx, access, parent, template, true); err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	if err := validateTaskTemplateOwnerNodeAccess(ctx, access, parent, template); err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	disabledTypes, err := loadDisabledProjectTypes(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	if hasDisabledTaskTemplateTarget(template, disabledTypes) {
		return TaskTemplateSchedulePreview{}, workItemTypeDisabled()
	}
	calendar, err := s.loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	items, err := planTaskTemplateSchedule(ctx, calendar, template, input)
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	return TaskTemplateSchedulePreview{ConfigRevision: revision, CalendarRevision: calendar.Revision, Items: items}, tx.Commit()
}

func planTaskTemplateSchedule(ctx context.Context, calendar TenantWorkCalendar, template TaskTemplate, input TaskTemplateScheduleInput) ([]TaskTemplateScheduleItem, error) {
	anchor, err := time.Parse(time.DateOnly, input.AnchorDate)
	if err != nil {
		return nil, err
	}
	if len(template.ScheduleRules) != 0 {
		return planTaskTemplateRelativeSchedule(ctx, calendar, template, input)
	}
	step := 1
	if input.ScheduleDirection == "backward" {
		step = -1
	}
	working := newWorkCalendarEvaluator(calendar)
	anchor, err = findTaskTemplateWorkday(ctx, working, anchor, step, 1)
	if err != nil {
		return nil, err
	}
	positions := make(map[string]int, len(template.Items))
	for i, item := range template.Items {
		positions[item.ID] = i
	}

	// Walk dependencies forward from roots or backward from leaves. Bounds
	// accumulate until every linked task in the chosen direction is scheduled.
	waiting := make([]int, len(template.Items))
	neighbors := make([][]int, len(template.Items))
	for i, item := range template.Items {
		for _, dependency := range item.DependsOn {
			previous, ok := positions[dependency]
			if !ok {
				return nil, invalidTaskTemplateScheduleDependency()
			}
			if !item.scheduleLinksPredecessor(dependency) {
				continue
			}
			from, to := previous, i
			if step < 0 {
				from, to = i, previous
			}
			neighbors[from] = append(neighbors[from], to)
			waiting[to]++
		}
	}
	queue := make([]int, 0, len(template.Items))
	bounds := make([]time.Time, len(template.Items))
	for i, count := range waiting {
		bounds[i] = anchor
		if count == 0 {
			queue = append(queue, i)
		}
	}
	result := make([]TaskTemplateScheduleItem, len(template.Items))
	for head := 0; head < len(queue); head++ {
		i := queue[head]
		item := template.Items[i]
		duration := 1
		if item.DurationWorkdays != nil {
			duration = *item.DurationWorkdays
		}
		start, err := findTaskTemplateWorkday(ctx, working, bounds[i], step, 1)
		if err != nil {
			return nil, err
		}
		finish, err := findTaskTemplateWorkday(ctx, working, start, step, duration)
		if err != nil {
			return nil, err
		}
		startDate, dueDate := start, finish
		if step < 0 {
			startDate, dueDate = finish, start
		}
		result[i] = TaskTemplateScheduleItem{ItemID: item.ID, Title: item.Title, OwnerNodeID: item.OwnerNodeID, Schedule: Schedule{
			StartDate: startDate.Format(time.DateOnly), DueDate: dueDate.Format(time.DateOnly), EstimateMinutes: item.EstimateMinutes,
		}}
		bound := finish.AddDate(0, 0, step)
		for _, neighbor := range neighbors[i] {
			if step > 0 && bound.After(bounds[neighbor]) || step < 0 && bound.Before(bounds[neighbor]) {
				bounds[neighbor] = bound
			}
			waiting[neighbor]--
			if waiting[neighbor] == 0 {
				queue = append(queue, neighbor)
			}
		}
	}
	if len(queue) != len(template.Items) {
		return nil, invalidTaskTemplateScheduleDependency()
	}
	return result, nil
}

func planTaskTemplateRelativeSchedule(ctx context.Context, calendar TenantWorkCalendar, template TaskTemplate, input TaskTemplateScheduleInput) ([]TaskTemplateScheduleItem, error) {
	rows := make([]RecordPlanRow, 0, len(template.Items))
	var edges []recordPlanScheduleEdge
	for _, item := range template.Items {
		id := (TaskTemplateScheduleEndpoint{TaskItemID: item.ID}).graphID()
		rows = append(rows, RecordPlanRow{ID: id, Kind: "task", Title: item.Title,
			Schedule: &Schedule{EstimateMinutes: item.EstimateMinutes}, BaseDurationWorkdays: item.DurationWorkdays})
		for _, predecessor := range item.DependsOn {
			if item.scheduleLinksPredecessor(predecessor) {
				edges = append(edges, recordPlanScheduleEdge{From: (TaskTemplateScheduleEndpoint{TaskItemID: predecessor}).graphID(),
					To: id, Kind: taskDependencyFinishToStart})
			}
		}
	}
	for _, entry := range template.ScheduleRules {
		if entry.Source.NodeID != "" || entry.Target.NodeID != "" {
			return nil, invalid("task_template_schedule_parent_rule", "此模板引用了父流程节点日期，请先生成任务，再在计划表中统一排期")
		}
		rule := RecordPlanDateRule{SourceRowID: entry.Source.graphID(), TargetRowID: entry.Target.graphID(),
			SourceDate: entry.SourceDate, TargetDate: entry.TargetDate, OffsetWorkdays: entry.OffsetWorkdays}
		edges = append(edges, recordPlanScheduleEdge{From: rule.SourceRowID, To: rule.TargetRowID, Rule: &rule})
	}
	items, err := planNormalizedRecordSchedule(ctx, calendar, rows, edges, RecordPlanScheduleInput{
		AnchorDate: input.AnchorDate, Direction: input.ScheduleDirection,
	})
	if err != nil {
		return nil, err
	}
	result := make([]TaskTemplateScheduleItem, len(items))
	for index, item := range template.Items {
		result[index] = TaskTemplateScheduleItem{ItemID: item.ID, Title: item.Title, OwnerNodeID: item.OwnerNodeID, Schedule: items[index].Schedule}
	}
	return result, nil
}

func invalidTaskTemplateScheduleDependency() error {
	return invalid("invalid_task_template_dependency", "排期依赖须属于同一模板且不能形成循环")
}

func findTaskTemplateWorkday(ctx context.Context, calendar workCalendarEvaluator, date time.Time, step, count int) (time.Time, error) {
	for date.Year() > 0 && date.Year() <= 9999 {
		if err := ctx.Err(); err != nil {
			return time.Time{}, err
		}
		if calendar.isWorking(date) {
			count--
			if count == 0 {
				return date, nil
			}
		}
		date = date.AddDate(0, 0, step)
	}
	return time.Time{}, invalid("task_template_schedule_out_of_range", "在支持的日期范围内找不到足够的工作日")
}
