package store

import (
	"context"
	"slices"
	"time"
)

func planRecordScheduleChange(ctx context.Context, calendar workCalendarEvaluator, rows []RecordPlanRow, edges []recordPlanScheduleEdge,
	change RecordPlanScheduleChange, step int) ([]RecordPlanScheduleItem, error) {
	graph, err := buildRecordPlanScheduleGraph(rows, edges, step)
	if err != nil {
		return nil, err
	}
	requested, found := graph.positions[change.RowID]
	if !found {
		return nil, invalid("invalid_record_plan_schedule", "请选择本次计划表中的任务或流程节点")
	}
	order := recordPlanScheduleOrder(graph)
	if len(order) != len(rows) {
		return nil, conflict("record_plan_schedule_cycle", "计划表依赖存在循环，无法重排")
	}
	origin, originDates, err := prepareRecordPlanChange(ctx, calendar, rows[requested], change, step)
	if err != nil {
		return nil, err
	}
	propagate := recordPlanChangeMovesDates(origin)
	if !propagate && len(change.KeepRowIDs) == 0 {
		return []RecordPlanScheduleItem{origin}, nil
	}

	affected := make([]bool, len(rows))
	affected[requested] = true
	for _, index := range order {
		if affected[index] {
			for _, next := range graph.neighbors[index] {
				affected[next.index] = true
			}
		}
	}
	kept, err := keptRecordPlanChangeDates(calendar, rows, graph, affected, change.KeepRowIDs)
	if err != nil {
		return nil, err
	}
	if !propagate {
		return []RecordPlanScheduleItem{origin}, nil
	}

	bounds := make([]recordPlanDates, len(rows))
	unbounded := time.Date(0, time.December, 31, 0, 0, 0, 0, time.UTC)
	if step < 0 {
		unbounded = time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	for index := range bounds {
		bounds[index] = recordPlanDates{start: unbounded, finish: unbounded}
	}
	if err := boundRecordPlanChangeFromOutside(ctx, calendar, rows, graph, affected, kept, bounds, step, requested); err != nil {
		return nil, err
	}
	if !originDates.satisfies(bounds[requested], step) {
		return nil, recordPlanChangeConflict()
	}

	items := make([]RecordPlanScheduleItem, len(rows))
	references := make([][]string, len(rows))
	originAnchor := originDates.start
	if step < 0 {
		originAnchor = originDates.finish
	}
	for _, index := range order {
		if !affected[index] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dates := originDates
		if index == requested {
			items[index] = origin
		} else {
			item := newRecordPlanScheduleItem(rows[index])
			item.Reason = "dependency"
			slices.Sort(references[index])
			item.RelatedRowIDs = slices.Compact(references[index])
			dates, err = planRelatedRecordScheduleChange(ctx, calendar, &item, kept, index, bounds[index], originAnchor, step)
			if err != nil {
				return nil, err
			}
			setRecordPlanScheduleDates(&item, dates)
			items[index] = item
		}
		for _, next := range graph.neighbors[index] {
			if err := boundRecordPlanNeighbor(ctx, calendar, &bounds[next.index], dates, next.recordPlanScheduleConstraint, step); err != nil {
				if _, fixed := kept[next.index]; fixed && isRecordPlanScheduleOutOfRange(err) {
					return nil, recordPlanChangeKeepConflict()
				}
				return nil, err
			}
			references[next.index] = append(references[next.index], rows[index].ID)
		}
	}
	return slices.DeleteFunc(items, func(item RecordPlanScheduleItem) bool { return item.RowID == "" }), nil
}

func keptRecordPlanChangeDates(calendar workCalendarEvaluator, rows []RecordPlanRow, graph recordPlanScheduleGraph,
	affected []bool, ids []string) (map[int]recordPlanDates, error) {
	kept := make(map[int]recordPlanDates, len(ids))
	for _, id := range ids {
		index, found := graph.positions[id]
		if !found || !affected[index] {
			return nil, invalid("invalid_record_plan_schedule", "只能保留本次联动范围内活动的日期")
		}
		if rows[index].IsMilestone {
			continue
		}
		start, finish, _ := rows[index].Schedule.columns()
		startDay, validStart := parseRecordPlanWorkingDate(calendar, start)
		finishDay, validFinish := parseRecordPlanWorkingDate(calendar, finish)
		if !validStart || !validFinish || startDay.After(finishDay) {
			return nil, conflict("record_plan_schedule_change_keep_conflict", "保留日期的活动须有完整、有效的工作日起止日期")
		}
		kept[index] = recordPlanDates{start: startDay, finish: finishDay}
	}
	for index, row := range rows {
		if affected[index] && row.IsMilestone {
			dates, err := fixedRecordPlanMilestoneDates(calendar, row.Schedule)
			if err != nil {
				return nil, err
			}
			kept[index] = dates
		}
	}
	return kept, nil
}

func planRelatedRecordScheduleChange(ctx context.Context, calendar workCalendarEvaluator, item *RecordPlanScheduleItem,
	kept map[int]recordPlanDates, index int, bounds recordPlanDates, originAnchor time.Time, step int) (recordPlanDates, error) {
	if dates, fixed := kept[index]; fixed {
		if !dates.satisfies(bounds, step) {
			return recordPlanDates{}, recordPlanChangeKeepConflict()
		}
		item.Fixed = true
		return dates, nil
	}
	if _, err := prepareRecordPlanCalendarItem(ctx, calendar, item); err != nil {
		return recordPlanDates{}, err
	}
	return scheduleRecordPlanAffectedActivity(ctx, calendar, bounds, originAnchor, item.Current, step, item.Workdays)
}

func recordPlanScheduleOrder(graph recordPlanScheduleGraph) []int {
	waiting := slices.Clone(graph.incoming)
	order := make([]int, 0, len(waiting))
	for index, count := range waiting {
		if count == 0 {
			order = append(order, index)
		}
	}
	for head := 0; head < len(order); head++ {
		for _, next := range graph.neighbors[order[head]] {
			waiting[next.index]--
			if waiting[next.index] == 0 {
				order = append(order, next.index)
			}
		}
	}
	return order
}

func prepareRecordPlanChange(ctx context.Context, calendar workCalendarEvaluator, row RecordPlanRow, change RecordPlanScheduleChange,
	step int) (RecordPlanScheduleItem, recordPlanDates, error) {
	if row.IsMilestone {
		return RecordPlanScheduleItem{}, recordPlanDates{}, invalid("invalid_record_milestone_schedule", "请在计划表编辑里程碑截止日")
	}
	item := newRecordPlanScheduleItem(row)
	item.Reason = "requested"
	if change.Schedule != nil {
		start, validStart := parseRecordPlanWorkingDate(calendar, change.Schedule.StartDate)
		finish, validFinish := parseRecordPlanWorkingDate(calendar, change.Schedule.DueDate)
		if !validStart || !validFinish {
			return RecordPlanScheduleItem{}, recordPlanDates{}, invalid("record_plan_schedule_change_nonworking_date", "开始和截止日期均须为企业日历中的工作日")
		}
		workdays, err := countRecordPlanWorkdays(ctx, calendar, start, finish)
		if err != nil {
			return RecordPlanScheduleItem{}, recordPlanDates{}, err
		}
		if workdays > maxRecordPlanWorkdays {
			return RecordPlanScheduleItem{}, recordPlanDates{}, invalid("invalid_record_plan_schedule", "表单排期不能超过 366 个工作日")
		}
		dates := recordPlanDates{start: start, finish: finish}
		item.Schedule.EstimateMinutes = change.Schedule.EstimateMinutes
		item.Workdays = workdays
		setRecordPlanScheduleDates(&item, dates)
		return item, dates, nil
	}
	date := change.Date
	if date == "" {
		date = directionalRecordPlanDate(item.Current, step)
		if date == "" && change.PlannedDuration == nil {
			return RecordPlanScheduleItem{}, recordPlanDates{}, invalid("record_plan_schedule_change_date_required", "调整工期须指定日期，或使用该活动已有的计划起止日期")
		}
	}
	if duration := change.PlannedDuration; duration != nil {
		item.PlannedDurationChanged = !equalRecordPlanDuration(item.PlannedDurationWorkdays, duration.Workdays)
		item.PlannedDurationWorkdays = duration.Workdays
		if item.PlannedDurationChanged {
			item.Workdays = 1
			if item.BaseDurationWorkdays != nil {
				item.Workdays = *item.BaseDurationWorkdays
			}
			if duration.Workdays != nil {
				item.Workdays = *duration.Workdays
			}
		}
		if date == "" || (!item.PlannedDurationChanged && change.Date == "") {
			start, due, estimate := item.Current.columns()
			item.Schedule = Schedule{StartDate: start, DueDate: due, EstimateMinutes: estimate}
			item.Changed = item.PlannedDurationChanged
			return item, recordPlanDates{}, nil
		}
	}
	anchor, ok := parseRecordPlanWorkingDate(calendar, date)
	if !ok {
		return RecordPlanScheduleItem{}, recordPlanDates{}, invalid("record_plan_schedule_change_nonworking_date", "单项调整的日期须为企业日历中的工作日")
	}
	if change.Workdays != nil {
		item.Workdays = *change.Workdays
	}
	if _, err := prepareRecordPlanCalendarItem(ctx, calendar, &item); err != nil {
		return RecordPlanScheduleItem{}, recordPlanDates{}, err
	}
	other, err := seekRecordPlanWorkday(ctx, calendar, anchor, step, item.Workdays)
	if err != nil {
		return RecordPlanScheduleItem{}, recordPlanDates{}, err
	}
	dates := recordPlanDates{start: anchor, finish: other}
	if step < 0 {
		dates.start, dates.finish = dates.finish, dates.start
	}
	setRecordPlanScheduleDates(&item, dates)
	item.Changed = item.Changed || item.PlannedDurationChanged
	return item, dates, nil
}

func recordPlanChangeMovesDates(item RecordPlanScheduleItem) bool {
	start, finish, _ := item.Current.columns()
	return start != item.Schedule.StartDate || finish != item.Schedule.DueDate
}

func boundRecordPlanChangeFromOutside(ctx context.Context, calendar workCalendarEvaluator, rows []RecordPlanRow, graph recordPlanScheduleGraph,
	affected []bool, kept map[int]recordPlanDates, bounds []recordPlanDates, step, requested int) error {
	for index, neighbors := range graph.neighbors {
		if affected[index] {
			continue
		}
		for _, next := range neighbors {
			if !affected[next.index] {
				continue
			}
			raw := recordPlanScheduleRowBoundaryDate(rows[index], next.sourceDate)
			date, ok := parseRecordPlanWorkingDate(calendar, raw)
			if !ok {
				return conflict("record_plan_schedule_change_boundary_required", "范围外的依赖活动须填写规则引用的工作日日期，才能调整本项排期")
			}
			// The constraint uses only the referenced endpoint of the fixed row.
			dates := recordPlanDates{start: date, finish: date}
			if err := boundRecordPlanNeighbor(ctx, calendar, &bounds[next.index], dates, next.recordPlanScheduleConstraint, step); err != nil {
				if isRecordPlanScheduleOutOfRange(err) {
					if next.index == requested {
						return recordPlanChangeConflict()
					}
					if _, fixed := kept[next.index]; fixed {
						return recordPlanChangeKeepConflict()
					}
				}
				return err
			}
		}
	}
	return nil
}

func scheduleRecordPlanAffectedActivity(ctx context.Context, calendar workCalendarEvaluator, bounds recordPlanDates,
	originAnchor time.Time, current *Schedule, step, duration int) (recordPlanDates, error) {
	primary, secondary := bounds.start, bounds.finish
	if step < 0 {
		primary, secondary = secondary, primary
	}
	if primary.Year() >= 1 && primary.Year() <= 9999 {
		return scheduleRecordPlanActivity(ctx, calendar, bounds, step, duration)
	}
	if secondary.Year() >= 1 && secondary.Year() <= 9999 {
		other, err := seekRecordPlanWorkday(ctx, calendar, secondary, -step, duration)
		if err == nil {
			if step < 0 {
				return recordPlanDates{start: secondary, finish: other}, nil
			}
			return recordPlanDates{start: other, finish: secondary}, nil
		}
		if !isRecordPlanScheduleOutOfRange(err) {
			return recordPlanDates{}, err
		}
		// At the supported date boundary, account for duration by moving
		// past the secondary bound in the scheduling direction.
		minimum := time.Date(1, time.January, 1, 0, 0, 0, 0, time.UTC)
		maximum := time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)
		primary = minimum
		if step < 0 {
			primary = maximum
		}
		primary, err = seekRecordPlanWorkday(ctx, calendar, primary, step, 1)
		if err != nil {
			return recordPlanDates{}, err
		}
	} else {
		// Every usable date satisfies the bounds if the signed shifts all
		// leave the supported domain in the permissive direction.
		var ok bool
		primary, ok = parseRecordPlanWorkingDate(calendar, directionalRecordPlanDate(current, step))
		if !ok {
			primary = originAnchor
		}
	}
	if step < 0 {
		bounds.finish = primary
	} else {
		bounds.start = primary
	}
	return scheduleRecordPlanActivity(ctx, calendar, bounds, step, duration)
}

func directionalRecordPlanDate(schedule *Schedule, step int) string {
	start, finish, _ := schedule.columns()
	if step < 0 {
		return finish
	}
	return start
}

func parseRecordPlanWorkingDate(calendar workCalendarEvaluator, value string) (time.Time, bool) {
	day, err := time.Parse(time.DateOnly, value)
	return day, err == nil && day.Year() > 0 && day.Format(time.DateOnly) == value && calendar.isWorking(day)
}

func recordPlanChangeConflict() error {
	return conflict("record_plan_schedule_change_conflict", "单项调整的日期或工期与范围外活动的依赖约束冲突")
}

func recordPlanChangeKeepConflict() error {
	return conflict("record_plan_schedule_change_keep_conflict", "保留的日期与本次联动的依赖约束冲突")
}
