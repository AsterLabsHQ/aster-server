package planning

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

// PreviewTaskTemplateSchedule calculates the deterministic schedule for applying a task template.
func (s *Service) PreviewTaskTemplateSchedule(ctx context.Context, actor planningbiz.Actor, projectID, recordID, templateID string, input planningbiz.TaskTemplateScheduleInput) (planningbiz.TaskTemplateSchedulePreview, error) {
	if input.ScheduleDirection == "" {
		return planningbiz.TaskTemplateSchedulePreview{}, planningbiz.Invalid("invalid_task_template_schedule", "请选择自动排期方向")
	}
	if err := planningmodel.ValidateTaskTemplateScheduleOptions(input.AnchorDate, input.ScheduleDirection, nil); err != nil {
		return planningbiz.TaskTemplateSchedulePreview{}, err
	}
	var result planningbiz.TaskTemplateSchedulePreview
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		form, err := authorizeRecordFormAccess(ctx, tx, actor, projectID, applicationScopeWorkItemsWrite, true)
		if err != nil {
			return err
		}
		revision := form.revision
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		access, err := s.loadPlanAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
			return err
		}
		parent, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		templates, err := loadVisibleTaskTemplates(ctx, access, revision)
		if err != nil {
			return err
		}
		template, found := indexBy(templates, func(item configmodel.TaskTemplate) string { return item.ID })[templateID]
		if !found {
			return taskTemplateNotFound()
		}
		if template.ParentTypeID != parent.TypeID {
			return planningbiz.Invalid("task_template_parent_type", "此任务模板不适用于该工作项类型")
		}
		if template.ChangesParentPlan() {
			if _, err := authorizePlanTopology(ctx, tx, actor, false); err != nil {
				return err
			}
		}
		if err := validateTaskTemplateParentWorkflow(ctx, access, parent, template, true); err != nil {
			return err
		}
		if err := validateTaskTemplateOwnerNodeAccess(ctx, access, parent, template); err != nil {
			return err
		}
		disabledTypes, err := loadDisabledProjectTypes(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return err
		}
		if configmodel.HasDisabledTaskTemplateTarget(template, disabledTypes) {
			return conflict("work_item_type_disabled", "此工作项类型已停用，无法新建工作项")
		}
		calendar, err := loadTenantWorkCalendarTx(ctx, tx, actor.TenantID())
		if err != nil {
			return err
		}
		items, err := planTaskTemplateSchedule(ctx, calendar, template, input)
		if err != nil {
			return err
		}
		result = planningbiz.TaskTemplateSchedulePreview{ConfigRevision: revision, CalendarRevision: calendar.Revision, Items: items}
		return nil
	})
	return result, err
}

func planTaskTemplateSchedule(ctx context.Context, calendar planningbiz.TenantWorkCalendar, template configmodel.TaskTemplate, input planningbiz.TaskTemplateScheduleInput) ([]TaskTemplateScheduleItem, error) {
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

	waiting := make([]int, len(template.Items))
	neighbors := make([][]int, len(template.Items))
	for i, item := range template.Items {
		for _, dependency := range item.DependsOn {
			previous, ok := positions[dependency]
			if !ok {
				return nil, invalidTaskTemplateScheduleDependency()
			}
			if !item.ScheduleLinksPredecessor(dependency) {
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
		result[i] = TaskTemplateScheduleItem{ItemID: item.ID, Title: item.Title, OwnerNodeID: item.OwnerNodeID, Schedule: planningbiz.Schedule{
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

type templateRelativeDates struct {
	start, finish time.Time
}

type templateRelativeConstraint struct {
	sourceDate string
	targetDate string
	offset     int
}

type templateRelativeNeighbor struct {
	index int
	templateRelativeConstraint
}

func planTaskTemplateRelativeSchedule(ctx context.Context, calendar planningbiz.TenantWorkCalendar, template configmodel.TaskTemplate, input planningbiz.TaskTemplateScheduleInput) ([]TaskTemplateScheduleItem, error) {
	if len(template.Items) == 0 {
		return nil, planningbiz.Invalid("invalid_record_plan_schedule", "计划表须包含活动，且活动数量不能超出排期上限")
	}
	positions := make(map[string]int, len(template.Items))
	for i, item := range template.Items {
		id := (configmodel.TaskTemplateScheduleEndpoint{TaskItemID: item.ID}).GraphID()
		if _, dup := positions[id]; id == "" || dup {
			return nil, planningbiz.Invalid("invalid_record_plan_schedule", "排期只支持有效且唯一的任务和流程节点")
		}
		positions[id] = i
	}
	var edges []recordPlanScheduleEdge
	for _, item := range template.Items {
		id := (configmodel.TaskTemplateScheduleEndpoint{TaskItemID: item.ID}).GraphID()
		for _, predecessor := range item.DependsOn {
			if item.ScheduleLinksPredecessor(predecessor) {
				edges = append(edges, recordPlanScheduleEdge{
					From: (configmodel.TaskTemplateScheduleEndpoint{TaskItemID: predecessor}).GraphID(),
					To:   id,
					Kind: taskDependencyFinishToStart,
				})
			}
		}
	}
	for _, entry := range template.ScheduleRules {
		if entry.Source.NodeID != "" || entry.Target.NodeID != "" {
			return nil, planningbiz.Invalid("task_template_schedule_parent_rule", "此模板引用了父流程节点日期，请先生成任务，再在计划表中统一排期")
		}
		rule := planningbiz.RecordPlanDateRule{
			SourceRowID: entry.Source.GraphID(), TargetRowID: entry.Target.GraphID(),
			SourceDate: entry.SourceDate, TargetDate: entry.TargetDate, OffsetWorkdays: entry.OffsetWorkdays,
		}
		edges = append(edges, recordPlanScheduleEdge{From: rule.SourceRowID, To: rule.TargetRowID, Rule: &rule})
	}

	working := newWorkCalendarEvaluator(calendar)
	step := 1
	if input.ScheduleDirection == "backward" {
		step = -1
	}
	anchor, _ := time.Parse(time.DateOnly, input.AnchorDate)
	anchor, err := seekTemplateScheduleWorkday(ctx, working, anchor, step, 1)
	if err != nil {
		return nil, err
	}

	neighbors := make([][]templateRelativeNeighbor, len(template.Items))
	waiting := make([]int, len(template.Items))
	for _, edge := range edges {
		from, fromFound := positions[edge.From]
		to, toFound := positions[edge.To]
		constraint, valid := templateEdgeConstraint(edge)
		if !fromFound || !toFound || !valid {
			return nil, conflict("record_plan_schedule_incomplete", "依赖端点不在本次计划排期中")
		}
		if step < 0 {
			from, to = to, from
			constraint.sourceDate, constraint.targetDate = constraint.targetDate, constraint.sourceDate
			constraint.offset = -constraint.offset
		}
		neighbors[from] = append(neighbors[from], templateRelativeNeighbor{index: to, templateRelativeConstraint: constraint})
		waiting[to]++
	}

	bounds := make([]templateRelativeDates, len(template.Items))
	dates := make([]templateRelativeDates, len(template.Items))
	queue := make([]int, 0, len(template.Items))
	latestDate := time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)
	for index, count := range waiting {
		if step > 0 {
			bounds[index].start = anchor
		} else {
			bounds[index] = templateRelativeDates{start: latestDate, finish: anchor}
		}
		if count == 0 {
			queue = append(queue, index)
		}
	}
	result := make([]TaskTemplateScheduleItem, len(template.Items))
	for head := 0; head < len(queue); head++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		index := queue[head]
		item := template.Items[index]
		duration := 1
		if item.DurationWorkdays != nil {
			duration = *item.DurationWorkdays
		}
		scheduled, err := scheduleTemplateRelativeActivity(ctx, working, bounds[index], step, duration)
		if err != nil {
			return nil, err
		}
		dates[index] = scheduled
		result[index] = TaskTemplateScheduleItem{
			ItemID:      item.ID,
			Title:       item.Title,
			OwnerNodeID: item.OwnerNodeID,
			Schedule: planningbiz.Schedule{
				StartDate:       scheduled.start.Format(time.DateOnly),
				DueDate:         scheduled.finish.Format(time.DateOnly),
				EstimateMinutes: item.EstimateMinutes,
			},
		}
		for _, neighbor := range neighbors[index] {
			if err := boundTemplateRelativeNeighbor(ctx, working, &bounds[neighbor.index], scheduled, neighbor.templateRelativeConstraint, step); err != nil {
				return nil, err
			}
			waiting[neighbor.index]--
			if waiting[neighbor.index] == 0 {
				queue = append(queue, neighbor.index)
			}
		}
	}
	if len(queue) != len(template.Items) {
		return nil, conflict("record_plan_schedule_cycle", "计划表依赖存在循环，无法重排")
	}
	return result, nil
}

func templateEdgeConstraint(edge recordPlanScheduleEdge) (templateRelativeConstraint, bool) {
	if rule := edge.Rule; rule != nil {
		if rule.SourceRowID != edge.From || rule.TargetRowID != edge.To ||
			(rule.SourceDate != "start" && rule.SourceDate != "finish") ||
			(rule.TargetDate != "start" && rule.TargetDate != "finish") ||
			rule.OffsetWorkdays < -366 || rule.OffsetWorkdays > 366 {
			return templateRelativeConstraint{}, false
		}
		offset := rule.OffsetWorkdays
		if rule.SourceDate != rule.TargetDate {
			if rule.SourceDate == "finish" {
				offset++
			} else {
				offset--
			}
		}
		return templateRelativeConstraint{sourceDate: rule.SourceDate, targetDate: rule.TargetDate, offset: offset}, true
	}
	switch edge.Kind {
	case taskDependencyFinishToStart:
		return templateRelativeConstraint{sourceDate: "finish", targetDate: "start", offset: 1}, true
	case taskDependencyFinishToFinish:
		return templateRelativeConstraint{sourceDate: "finish", targetDate: "finish"}, true
	default:
		return templateRelativeConstraint{}, false
	}
}

func scheduleTemplateRelativeActivity(ctx context.Context, calendar workCalendarEvaluator, bound templateRelativeDates, step, duration int) (templateRelativeDates, error) {
	if step < 0 {
		finish := bound.finish
		start, err := seekTemplateScheduleWorkday(ctx, calendar, finish, step, duration)
		if err == nil && start.After(bound.start) {
			start = bound.start
			finish, err = seekTemplateScheduleWorkday(ctx, calendar, start, -step, duration)
		}
		return templateRelativeDates{start: start, finish: finish}, err
	}
	start := bound.start
	finish, err := seekTemplateScheduleWorkday(ctx, calendar, start, step, duration)
	if err == nil && finish.Before(bound.finish) {
		finish = bound.finish
		start, err = seekTemplateScheduleWorkday(ctx, calendar, finish, -step, duration)
	}
	return templateRelativeDates{start: start, finish: finish}, err
}

func boundTemplateRelativeNeighbor(ctx context.Context, calendar workCalendarEvaluator, bounds *templateRelativeDates, scheduled templateRelativeDates,
	constraint templateRelativeConstraint, step int,
) error {
	limit := scheduled.start
	if constraint.sourceDate == "finish" {
		limit = scheduled.finish
	}
	target := &bounds.start
	if constraint.targetDate == "finish" {
		target = &bounds.finish
	}
	if constraint.offset*step <= 0 && !templateDateRestricts(*target, limit, step) {
		return nil
	}
	if constraint.offset != 0 {
		direction := 1
		if constraint.offset < 0 {
			direction = -1
		}
		shifted, err := seekTemplateScheduleWorkday(ctx, calendar, limit.AddDate(0, 0, direction), direction, constraint.offset*direction)
		if err != nil {
			var domain *errs.Error
			if direction != step && errors.As(err, &domain) && domain.Code == "record_plan_schedule_out_of_range" {
				return nil
			}
			return err
		}
		limit = shifted
	}
	if templateDateRestricts(*target, limit, step) {
		*target = limit
	}
	return nil
}

func templateDateRestricts(previous, candidate time.Time, step int) bool {
	if step < 0 {
		return candidate.Before(previous)
	}
	return candidate.After(previous)
}

func seekTemplateScheduleWorkday(ctx context.Context, calendar workCalendarEvaluator, date time.Time, step, count int) (time.Time, error) {
	day, err := findTaskTemplateWorkday(ctx, calendar, date, step, count)
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Code == "task_template_schedule_out_of_range" {
		return time.Time{}, planningbiz.Invalid("record_plan_schedule_out_of_range", "在支持的日期范围内找不到足够的工作日")
	}
	return day, err
}

func invalidTaskTemplateScheduleDependency() error {
	return planningbiz.Invalid("invalid_task_template_dependency", "排期依赖须属于同一模板且不能形成循环")
}

func findTaskTemplateWorkday(ctx context.Context, calendar workCalendarEvaluator, date time.Time, step, count int) (time.Time, error) {
	return planningmodel.FindTaskTemplateWorkday(calendar.isWorking, ctx.Err, date, step, count)
}
