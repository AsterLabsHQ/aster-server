package planning

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/platform/errs"
)

const (
	maxRecordPlanScheduleRows = planningkit.MaxRecordPlanScheduleRows
	maxRecordPlanWorkdays     = planningkit.MaxRecordPlanWorkdays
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

func buildRecordPlanScheduleGraph(rows []RecordPlanRow, edges []recordPlanScheduleEdge, step int) (recordPlanScheduleGraph, error) {
	graph := recordPlanScheduleGraph{
		positions: make(map[string]int, len(rows)),
		neighbors: make([][]recordPlanScheduleNeighbor, len(rows)),
		incoming:  make([]int, len(rows)),
	}
	for index, row := range rows {
		if _, duplicate := graph.positions[row.ID]; row.ID == "" || duplicate || (row.Kind != "task" && row.Kind != "node") {
			return recordPlanScheduleGraph{}, invalid("invalid_record_plan_schedule", "排期只支持有效且唯一的任务和流程节点")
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
			!planningkit.ValidRecordPlanRuleDate(rule.SourceDate) || !planningkit.ValidRecordPlanRuleDate(rule.TargetDate) ||
			rule.OffsetWorkdays < -366 || rule.OffsetWorkdays > 366 {
			return recordPlanScheduleConstraint{}, false
		}
		offset := rule.OffsetWorkdays
		// Start is the opening of a workday and finish is its closing.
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
	case planningkit.TaskDependencyFinishToStart:
		return recordPlanScheduleConstraint{sourceDate: "finish", targetDate: "start", offset: 1}, true
	case planningkit.TaskDependencyFinishToFinish:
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

func newRecordPlanScheduleItem(row RecordPlanRow) RecordPlanScheduleItem {
	_, _, minutes := row.Schedule.Columns()
	return RecordPlanScheduleItem{
		RowID:                   row.ID,
		Title:                   row.Title,
		Kind:                    row.Kind,
		IsMilestone:             row.IsMilestone,
		Current:                 row.Schedule,
		Schedule:                Schedule{EstimateMinutes: minutes},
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
			return recordPlanDates{}, invalid("invalid_record_plan_schedule", "固定日期的活动须同时填写计划开始和截止日期")
		}
		item.Workdays = defaultWorkdays
		return recordPlanDates{}, nil
	}
	if !validScheduleDate(start) || !validScheduleDate(finish) || start > finish {
		return recordPlanDates{}, invalid("invalid_record_plan_schedule", "活动的当前计划日期无效")
	}
	from, _ := time.Parse(time.DateOnly, start)
	until, _ := time.Parse(time.DateOnly, finish)
	if item.Fixed {
		if !calendar.isWorking(from) || !calendar.isWorking(until) {
			return recordPlanDates{}, invalid("invalid_record_plan_schedule", "固定日期的开始和截止日期须为工作日")
		}
		return recordPlanDates{start: from, finish: until}, nil
	}
	workdays, err := countRecordPlanWorkdays(ctx, calendar, from, until)
	if err != nil {
		return recordPlanDates{}, err
	}
	if workdays > maxRecordPlanWorkdays {
		return recordPlanDates{}, invalid("invalid_record_plan_schedule", "已有排期超过 366 个工作日，请指定工期或固定日期")
	}
	item.Workdays = workdays
	if item.Workdays == 0 {
		item.Workdays = defaultWorkdays
	}
	return recordPlanDates{}, nil
}

func fixedRecordPlanMilestoneDates(calendar workCalendarEvaluator, schedule *Schedule) (recordPlanDates, error) {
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
		return time.Time{}, invalid("record_plan_schedule_out_of_range", "在支持的日期范围内找不到足够的工作日")
	}
	return day, err
}

func recordPlanScheduleBoundaryDate(schedule *Schedule, field string) string {
	start, finish, _ := schedule.Columns()
	if field == "finish" {
		return finish
	}
	return start
}

func recordPlanScheduleRowBoundaryDate(row RecordPlanRow, field string) string {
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
			return nil, nil, nil, invalid(invalidCode, "须提供不重复且有效的跨项目计划根标识")
		}
		references[plan] = true
		projects = append(projects, plan.ProjectID)
	}
	slices.Sort(projects)
	return ordered, slices.Compact(projects), references, nil
}
