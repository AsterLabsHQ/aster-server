package planning

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

const (
	maxRecordPlanScheduleRows = planningmodel.MaxRecordPlanScheduleRows
	maxRecordPlanWorkdays     = planningmodel.MaxRecordPlanWorkdays
)

type recordPlanScheduleConstraint struct {
	sourceDate string
	targetDate string
	offset     int
}

type recordPlanScheduleNeighbor struct {
	index int
	recordPlanScheduleConstraint
}

type recordPlanDates struct {
	start  time.Time
	finish time.Time
}

type recordPlanScheduleGraph struct {
	positions map[string]int
	neighbors [][]recordPlanScheduleNeighbor
	incoming  []int
}

func normalizeRecordPlanScheduleInput(input planningbiz.RecordPlanScheduleInput) (planningbiz.RecordPlanScheduleInput, error) {
	if input.MilestoneNodeID != "" {
		if !configIdentifier.MatchString(input.MilestoneNodeID) || input.Direction != "" || input.AnchorDate != "" || input.Change != nil || input.ContainNodeID != "" {
			return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "里程碑排期须选择一个里程碑节点")
		}
		return normalizeRecordPlanBatchOptions(input)
	}
	if input.ContainNodeID != "" {
		if !configIdentifier.MatchString(input.ContainNodeID) || input.Direction != "" || input.AnchorDate != "" ||
			input.Change != nil || input.Durations != nil || input.FixedRowIDs != nil {
			return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "节点日期覆盖须指定节点，且不能混用其他排期参数")
		}
		return input, nil
	}
	if input.Direction != "forward" && input.Direction != "backward" {
		return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "须填写有效的排期基准日期，并选择正排或倒排")
	}
	if input.Change != nil {
		change := *input.Change
		endpoint, validRow := planningmodel.ParseActivityEndpoint(change.RowID)
		if !validRow || input.AnchorDate != "" || len(input.Durations) != 0 || len(input.FixedRowIDs) != 0 {
			return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "单项调整须指定活动和有效日期或 1 至 366 工作日的工期，且不能混用全表参数")
		}
		if err := normalizeRecordPlanChangeOrigin(&change, endpoint); err != nil {
			return planningbiz.RecordPlanScheduleInput{}, err
		}
		if len(change.KeepRowIDs) > maxRecordPlanScheduleRows-1 {
			return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "保留日期的活动超出数量上限")
		}
		change.KeepRowIDs = append([]string(nil), change.KeepRowIDs...)
		slices.Sort(change.KeepRowIDs)
		for index, id := range change.KeepRowIDs {
			if _, valid := planningmodel.ParseActivityEndpoint(id); !valid || id == change.RowID ||
				(index > 0 && id == change.KeepRowIDs[index-1]) {
				return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "保留日期须引用与发起活动不同且不重复的任务或流程节点")
			}
		}
		return planningbiz.RecordPlanScheduleInput{Direction: input.Direction, Change: &change}, nil
	}
	if input.AnchorDate == "" || !planningbiz.ValidScheduleDate(input.AnchorDate) {
		return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "须填写有效的排期基准日期，并选择正排或倒排")
	}
	return normalizeRecordPlanBatchOptions(input)
}

func normalizeRecordPlanBatchOptions(input planningbiz.RecordPlanScheduleInput) (planningbiz.RecordPlanScheduleInput, error) {
	if len(input.Durations)+len(input.FixedRowIDs) > maxRecordPlanScheduleRows {
		return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "排期设置超出计划表行数上限")
	}
	seen := make(map[string]bool, len(input.Durations)+len(input.FixedRowIDs))
	for _, entry := range input.Durations {
		if _, valid := planningmodel.ParseActivityEndpoint(entry.RowID); !valid || seen[entry.RowID] || entry.Workdays < 1 || entry.Workdays > maxRecordPlanWorkdays {
			return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "每个计划表活动只能设置一个 1 至 366 工作日的工期")
		}
		seen[entry.RowID] = true
	}
	for _, id := range input.FixedRowIDs {
		if _, valid := planningmodel.ParseActivityEndpoint(id); !valid || seen[id] {
			return planningbiz.RecordPlanScheduleInput{}, planningbiz.Invalid("invalid_record_plan_schedule", "固定日期的活动须唯一且不允许同时指定工期")
		}
		seen[id] = true
	}
	input.Durations = append([]planningbiz.RecordPlanScheduleDuration(nil), input.Durations...)
	input.FixedRowIDs = append([]string(nil), input.FixedRowIDs...)
	slices.SortFunc(input.Durations, func(a, b planningbiz.RecordPlanScheduleDuration) int { return cmp.Compare(a.RowID, b.RowID) })
	slices.Sort(input.FixedRowIDs)
	return input, nil
}

func normalizeRecordPlanChangeOrigin(change *RecordPlanScheduleChange, endpoint planningmodel.PlanActivityEndpoint) error {
	if change.PlannedDuration != nil {
		if !planningbiz.ValidScheduleDate(change.Date) || change.Workdays != nil || change.Schedule != nil ||
			change.ExpectedRecordRevision != nil || change.ExpectedPlanRevision != nil {
			return planningbiz.Invalid("invalid_record_plan_schedule", "计划工期可与基准日期一起指定，须与临时工期或完整排期分别提交")
		}
		duration := *change.PlannedDuration
		if duration.Workdays != nil {
			workdays := *duration.Workdays
			if workdays < 1 || workdays > maxRecordPlanWorkdays {
				return planningbiz.Invalid("invalid_record_plan_schedule", "计划工期须为 1 至 366 个工作日")
			}
			duration.Workdays = &workdays
		}
		change.PlannedDuration = &duration
		return nil
	}
	if change.Schedule == nil {
		if !planningbiz.ValidScheduleDate(change.Date) || (change.Date == "" && change.Workdays == nil) ||
			(change.Workdays != nil && (*change.Workdays < 1 || *change.Workdays > maxRecordPlanWorkdays)) ||
			change.ExpectedRecordRevision != nil || change.ExpectedPlanRevision != nil {
			return planningbiz.Invalid("invalid_record_plan_schedule", "单项调整须指定有效日期或 1 至 366 工作日的工期")
		}
		return nil
	}
	if change.Date != "" || change.Workdays != nil || change.Schedule.StartDate == "" || change.Schedule.DueDate == "" {
		return planningbiz.Invalid("invalid_record_plan_schedule", "按表单排期须指定完整的开始和截止日期，且须单独提交该日期范围")
	}
	if change.ExpectedRecordRevision == nil || *change.ExpectedRecordRevision < 1 ||
		(endpoint.NodeID != "" && change.ExpectedPlanRevision == nil) ||
		(change.ExpectedPlanRevision != nil && *change.ExpectedPlanRevision < 0) {
		return planningbiz.Invalid("invalid_record_plan_schedule", "按表单排期须提供有效的工作项或流程节点修订号")
	}
	normalized, err := normalizeSchedule(change.Schedule)
	if err != nil {
		return err
	}
	schedule := *normalized
	if schedule.EstimateMinutes != nil {
		minutes := *schedule.EstimateMinutes
		schedule.EstimateMinutes = &minutes
	}
	change.Schedule = &schedule
	recordRevision := *change.ExpectedRecordRevision
	change.ExpectedRecordRevision = &recordRevision
	if change.ExpectedPlanRevision != nil {
		planRevision := *change.ExpectedPlanRevision
		change.ExpectedPlanRevision = &planRevision
	}
	return nil
}

func planRecordSchedule(ctx context.Context, calendar planningbiz.TenantWorkCalendar, rows []planningbiz.RecordPlanRow, edges []recordPlanScheduleEdge,
	input planningbiz.RecordPlanScheduleInput) ([]RecordPlanScheduleItem, error) {
	input, err := normalizeRecordPlanScheduleInput(input)
	if err != nil {
		return nil, err
	}
	return planNormalizedRecordSchedule(ctx, calendar, rows, edges, input)
}

func planNormalizedRecordSchedule(ctx context.Context, calendar planningbiz.TenantWorkCalendar, rows []planningbiz.RecordPlanRow,
	edges []recordPlanScheduleEdge, input planningbiz.RecordPlanScheduleInput) ([]RecordPlanScheduleItem, error) {
	if len(rows) == 0 || len(rows) > maxRecordPlanScheduleRows {
		return nil, planningbiz.Invalid("invalid_record_plan_schedule", "计划表须包含活动，且活动数量不能超出排期上限")
	}
	working := newWorkCalendarEvaluator(calendar)
	step := 1
	if input.Direction == "backward" {
		step = -1
	}
	if input.Change != nil {
		return planRecordScheduleChange(ctx, working, rows, edges, *input.Change, step)
	}
	anchor, _ := time.Parse(time.DateOnly, input.AnchorDate)
	anchor, err := seekRecordPlanWorkday(ctx, working, anchor, step, 1)
	if err != nil {
		return nil, err
	}

	graph, err := buildRecordPlanScheduleGraph(rows, edges, step)
	if err != nil {
		return nil, err
	}
	items, dates, err := prepareRecordPlanCalendarItems(ctx, working, rows, graph.positions, input)
	if err != nil {
		return nil, err
	}
	waiting := graph.incoming

	bounds := make([]recordPlanDates, len(rows))
	queue := make([]int, 0, len(rows))
	latestDate := time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)
	for index, count := range waiting {
		if step > 0 {
			bounds[index].start = anchor
		} else {
			bounds[index] = recordPlanDates{start: latestDate, finish: anchor}
		}
		if count == 0 {
			queue = append(queue, index)
		}
	}
	for head := 0; head < len(queue); head++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		index := queue[head]
		item := &items[index]
		if !item.Fixed {
			dates[index], err = scheduleRecordPlanActivity(ctx, working, bounds[index], step, item.Workdays)
			if err != nil {
				return nil, err
			}
		} else if !dates[index].satisfies(bounds[index], step) {
			return nil, recordPlanScheduleFixedConflict()
		}
		setRecordPlanScheduleDates(item, dates[index])
		for _, neighbor := range graph.neighbors[index] {
			if err := boundRecordPlanNeighbor(ctx, working, &bounds[neighbor.index], dates[index], neighbor.recordPlanScheduleConstraint, step); err != nil {
				if items[neighbor.index].Fixed && isRecordPlanScheduleOutOfRange(err) {
					return nil, recordPlanScheduleFixedConflict()
				}
				return nil, err
			}
			waiting[neighbor.index]--
			if waiting[neighbor.index] == 0 {
				queue = append(queue, neighbor.index)
			}
		}
	}
	if len(queue) != len(rows) {
		return nil, conflict("record_plan_schedule_cycle", "计划表依赖存在循环，无法重排")
	}
	return items, nil
}

func buildRecordPlanScheduleGraph(rows []planningbiz.RecordPlanRow, edges []recordPlanScheduleEdge, step int) (recordPlanScheduleGraph, error) {
	graph := recordPlanScheduleGraph{
		positions: make(map[string]int, len(rows)),
		neighbors: make([][]recordPlanScheduleNeighbor, len(rows)),
		incoming:  make([]int, len(rows)),
	}
	for index, row := range rows {
		if _, duplicate := graph.positions[row.ID]; row.ID == "" || duplicate || (row.Kind != "task" && row.Kind != "node") {
			return recordPlanScheduleGraph{}, planningbiz.Invalid("invalid_record_plan_schedule", "排期只支持有效且唯一的任务和流程节点")
		}
		graph.positions[row.ID] = index
	}
	for _, edge := range edges {
		from, fromFound := graph.positions[edge.From]
		to, toFound := graph.positions[edge.To]
		constraint, valid := edge.constraint()
		if !fromFound || !toFound || !valid {
			return recordPlanScheduleGraph{}, conflict("record_plan_schedule_incomplete", "依赖端点不在本次计划排期中")
		}
		if edge.Rule != nil && ((rows[from].IsMilestone && constraint.sourceDate == "start") || (rows[to].IsMilestone && constraint.targetDate == "start")) {
			return recordPlanScheduleGraph{}, invalidRecordPlanMilestoneDateRule()
		}
		if step < 0 {
			from, to = to, from
			constraint.sourceDate, constraint.targetDate = constraint.targetDate, constraint.sourceDate
			constraint.offset = -constraint.offset
		}
		graph.neighbors[from] = append(graph.neighbors[from], recordPlanScheduleNeighbor{index: to, recordPlanScheduleConstraint: constraint})
		graph.incoming[to]++
	}
	return graph, nil
}

func setRecordPlanScheduleDates(item *RecordPlanScheduleItem, dates recordPlanDates) {
	if !item.IsMilestone {
		item.Schedule.StartDate = dates.start.Format(time.DateOnly)
	}
	item.Schedule.DueDate = dates.finish.Format(time.DateOnly)
	item.Changed = !item.Current.Equal(&item.Schedule)
}

func (edge recordPlanScheduleEdge) constraint() (recordPlanScheduleConstraint, bool) {
	if rule := edge.Rule; rule != nil {
		if rule.SourceRowID != edge.From || rule.TargetRowID != edge.To ||
			!planningmodel.ValidRecordPlanRuleDate(rule.SourceDate) || !planningmodel.ValidRecordPlanRuleDate(rule.TargetDate) ||
			rule.OffsetWorkdays < -366 || rule.OffsetWorkdays > 366 {
			return recordPlanScheduleConstraint{}, false
		}
		offset := rule.OffsetWorkdays
		if rule.SourceDate != rule.TargetDate {
			if rule.SourceDate == "finish" {
				offset++
			} else {
				offset--
			}
		}
		return recordPlanScheduleConstraint{sourceDate: rule.SourceDate, targetDate: rule.TargetDate, offset: offset}, true
	}
	switch edge.Kind {
	case planningmodel.TaskDependencyFinishToStart:
		return recordPlanScheduleConstraint{sourceDate: "finish", targetDate: "start", offset: 1}, true
	case planningmodel.TaskDependencyFinishToFinish:
		return recordPlanScheduleConstraint{sourceDate: "finish", targetDate: "finish"}, true
	default:
		return recordPlanScheduleConstraint{}, false
	}
}

func (dates recordPlanDates) satisfies(bound recordPlanDates, step int) bool {
	return !recordPlanDateRestricts(dates.start, bound.start, step) &&
		!recordPlanDateRestricts(dates.finish, bound.finish, step)
}

func recordPlanScheduleFixedConflict() error {
	return conflict("record_plan_schedule_fixed_conflict", "固定日期与排期基准或依赖约束冲突")
}

func prepareRecordPlanCalendarItems(ctx context.Context, calendar workCalendarEvaluator, rows []planningbiz.RecordPlanRow,
	positions map[string]int, input planningbiz.RecordPlanScheduleInput) ([]RecordPlanScheduleItem, []recordPlanDates, error) {
	items := make([]RecordPlanScheduleItem, len(rows))
	dates := make([]recordPlanDates, len(rows))
	for index, row := range rows {
		items[index] = newRecordPlanScheduleItem(row)
	}
	for _, entry := range input.Durations {
		index, found := positions[entry.RowID]
		if !found {
			return nil, nil, planningbiz.Invalid("invalid_record_plan_schedule", "工期设置须引用当前计划表中的活动")
		}
		if items[index].IsMilestone {
			return nil, nil, planningbiz.Invalid("invalid_record_milestone_schedule", "里程碑只填写截止日")
		}
		items[index].Workdays = entry.Workdays
	}
	for _, rowID := range input.FixedRowIDs {
		index, found := positions[rowID]
		if !found {
			return nil, nil, planningbiz.Invalid("invalid_record_plan_schedule", "固定日期须引用当前计划表中的活动")
		}
		items[index].Fixed = true
	}
	for index := range items {
		fixedDates, err := prepareRecordPlanCalendarItem(ctx, calendar, &items[index])
		if err != nil {
			return nil, nil, err
		}
		dates[index] = fixedDates
	}
	return items, dates, nil
}

func newRecordPlanScheduleItem(row planningbiz.RecordPlanRow) RecordPlanScheduleItem {
	_, _, minutes := row.Schedule.Columns()
	return RecordPlanScheduleItem{
		RowID:                   row.ID,
		Title:                   row.Title,
		Kind:                    row.Kind,
		IsMilestone:             row.IsMilestone,
		Current:                 row.Schedule,
		Schedule:                planningbiz.Schedule{EstimateMinutes: minutes},
		BaseDurationWorkdays:    row.BaseDurationWorkdays,
		PlannedDurationWorkdays: row.PlannedDurationWorkdays,
	}
}

func prepareRecordPlanCalendarItem(ctx context.Context, calendar workCalendarEvaluator, item *RecordPlanScheduleItem) (recordPlanDates, error) {
	if item.IsMilestone {
		item.Fixed = true
		return fixedRecordPlanMilestoneDates(calendar, item.Current)
	}
	if item.Workdays != 0 {
		return recordPlanDates{}, nil
	}
	if !item.Fixed && item.PlannedDurationWorkdays != nil {
		item.Workdays = *item.PlannedDurationWorkdays
		return recordPlanDates{}, nil
	}
	defaultWorkdays := 1
	if item.BaseDurationWorkdays != nil {
		defaultWorkdays = *item.BaseDurationWorkdays
	}
	start, finish, _ := item.Current.Columns()
	if start == "" || finish == "" {
		if item.Fixed {
			return recordPlanDates{}, planningbiz.Invalid("invalid_record_plan_schedule", "固定日期的活动须同时填写计划开始和截止日期")
		}
		item.Workdays = defaultWorkdays
		return recordPlanDates{}, nil
	}
	if !planningbiz.ValidScheduleDate(start) || !planningbiz.ValidScheduleDate(finish) || start > finish {
		return recordPlanDates{}, planningbiz.Invalid("invalid_record_plan_schedule", "活动的当前计划日期无效")
	}
	from, _ := time.Parse(time.DateOnly, start)
	until, _ := time.Parse(time.DateOnly, finish)
	if item.Fixed {
		if !calendar.isWorking(from) || !calendar.isWorking(until) {
			return recordPlanDates{}, planningbiz.Invalid("invalid_record_plan_schedule", "固定日期的开始和截止日期须为工作日")
		}
		return recordPlanDates{start: from, finish: until}, nil
	}
	workdays, err := countRecordPlanWorkdays(ctx, calendar, from, until)
	if err != nil {
		return recordPlanDates{}, err
	}
	if workdays > maxRecordPlanWorkdays {
		return recordPlanDates{}, planningbiz.Invalid("invalid_record_plan_schedule", "已有排期超过 366 个工作日，请指定工期或固定日期")
	}
	item.Workdays = workdays
	if item.Workdays == 0 {
		item.Workdays = defaultWorkdays
	}
	return recordPlanDates{}, nil
}

func fixedRecordPlanMilestoneDates(calendar workCalendarEvaluator, schedule *planningbiz.Schedule) (recordPlanDates, error) {
	_, due, _ := schedule.Columns()
	date, valid := parseRecordPlanWorkingDate(calendar, due)
	if !valid {
		return recordPlanDates{}, conflict("record_plan_milestone_due_required", "参与排期的里程碑须填写企业日历中的工作日作为截止日")
	}
	return recordPlanDates{start: date, finish: date}, nil
}

func scheduleRecordPlanActivity(ctx context.Context, calendar workCalendarEvaluator, bound recordPlanDates, step, duration int) (recordPlanDates, error) {
	if step < 0 {
		finish := bound.finish
		start, err := seekRecordPlanWorkday(ctx, calendar, finish, step, duration)
		if err == nil && start.After(bound.start) {
			start = bound.start
			finish, err = seekRecordPlanWorkday(ctx, calendar, start, -step, duration)
		}
		return recordPlanDates{start: start, finish: finish}, err
	}
	start := bound.start
	finish, err := seekRecordPlanWorkday(ctx, calendar, start, step, duration)
	if err == nil && finish.Before(bound.finish) {
		finish = bound.finish
		start, err = seekRecordPlanWorkday(ctx, calendar, finish, -step, duration)
	}
	return recordPlanDates{start: start, finish: finish}, err
}

func boundRecordPlanNeighbor(ctx context.Context, calendar workCalendarEvaluator, bounds *recordPlanDates, scheduled recordPlanDates,
	constraint recordPlanScheduleConstraint, step int) error {
	limit := scheduled.start
	if constraint.sourceDate == "finish" {
		limit = scheduled.finish
	}
	target := &bounds.start
	if constraint.targetDate == "finish" {
		target = &bounds.finish
	}
	if constraint.offset*step <= 0 && !recordPlanDateRestricts(*target, limit, step) {
		return nil
	}
	if constraint.offset != 0 {
		direction := 1
		if constraint.offset < 0 {
			direction = -1
		}
		shifted, err := seekRecordPlanWorkday(ctx, calendar, limit.AddDate(0, 0, direction), direction, constraint.offset*direction)
		if err != nil {
			if direction != step && isRecordPlanScheduleOutOfRange(err) {
				return nil
			}
			return err
		}
		limit = shifted
	}
	if recordPlanDateRestricts(*target, limit, step) {
		*target = limit
	}
	return nil
}

func recordPlanDateRestricts(previous, candidate time.Time, step int) bool {
	if step < 0 {
		return candidate.Before(previous)
	}
	return candidate.After(previous)
}

func isRecordPlanScheduleOutOfRange(err error) bool {
	var domain *errs.Error
	return errors.As(err, &domain) && domain.Code == "record_plan_schedule_out_of_range"
}

func seekRecordPlanWorkday(ctx context.Context, calendar workCalendarEvaluator, date time.Time, step, count int) (time.Time, error) {
	day, err := findTaskTemplateWorkday(ctx, calendar, date, step, count)
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Code == "task_template_schedule_out_of_range" {
		return time.Time{}, planningbiz.Invalid("record_plan_schedule_out_of_range", "在支持的日期范围内找不到足够的工作日")
	}
	return day, err
}

func recordPlanScheduleBoundaryDate(schedule *planningbiz.Schedule, field string) string {
	start, finish, _ := schedule.Columns()
	if field == "finish" {
		return finish
	}
	return start
}

func recordPlanScheduleRowBoundaryDate(row planningbiz.RecordPlanRow, field string) string {
	if row.IsMilestone {
		field = "finish"
	}
	return recordPlanScheduleBoundaryDate(row.Schedule, field)
}

func recordPlanDateRuleCycle(edges []recordPlanScheduleEdge) bool {
	rows := make(map[string]int)
	var adjacency [][]int
	var incoming []int
	vertex := func(id string) int {
		if index, exists := rows[id]; exists {
			return index
		}
		index := len(rows)
		rows[id] = index
		adjacency = append(adjacency, nil)
		incoming = append(incoming, 0)
		return index
	}
	for _, edge := range edges {
		from, to := vertex(edge.From), vertex(edge.To)
		adjacency[from] = append(adjacency[from], to)
		incoming[to]++
	}
	queue := make([]int, 0, len(rows))
	for index, count := range incoming {
		if count == 0 {
			queue = append(queue, index)
		}
	}
	for head := 0; head < len(queue); head++ {
		for _, next := range adjacency[queue[head]] {
			incoming[next]--
			if incoming[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	return len(queue) != len(rows)
}

func compareCrossProjectPlanReferences(a, b CrossProjectPlanReference) int {
	return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.RecordID, b.RecordID))
}

func compareCrossProjectPlanEndpoints(a, b CrossProjectPlanEndpoint) int {
	return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.RootRecordID, b.RootRecordID), cmp.Compare(a.ActivityID, b.ActivityID))
}

func crossProjectPlanReference(endpoint CrossProjectPlanEndpoint) CrossProjectPlanReference {
	return CrossProjectPlanReference{ProjectID: endpoint.ProjectID, RecordID: endpoint.RootRecordID}
}

func orderCrossProjectPlanReferences(plans []CrossProjectPlanReference, invalidCode string) ([]CrossProjectPlanReference, []string, map[CrossProjectPlanReference]bool, error) {
	ordered := slices.Clone(plans)
	slices.SortFunc(ordered, compareCrossProjectPlanReferences)
	references := make(map[CrossProjectPlanReference]bool, len(ordered))
	projects := make([]string, 0, len(ordered))
	for _, plan := range ordered {
		if !configIdentifier.MatchString(plan.ProjectID) || !validWorkItemID(plan.RecordID) || references[plan] {
			return nil, nil, nil, planningbiz.Invalid(invalidCode, "计划的项目和根工作项标识须有效且不重复")
		}
		references[plan] = true
		if len(projects) == 0 || projects[len(projects)-1] != plan.ProjectID {
			projects = append(projects, plan.ProjectID)
		}
	}
	if len(projects) < 2 {
		return nil, nil, nil, planningbiz.Invalid(invalidCode, "计划须至少来自两个项目")
	}
	return ordered, projects, references, nil
}
