package planning

import (
	"context"
	"slices"
	"time"
)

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
			start, due, estimate := item.Current.Columns()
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

func directionalRecordPlanDate(schedule *Schedule, step int) string {
	start, finish, _ := schedule.Columns()
	if step < 0 {
		return finish
	}
	return start
}

func parseRecordPlanWorkingDate(calendar workCalendarEvaluator, value string) (time.Time, bool) {
	day, err := time.Parse(time.DateOnly, value)
	return day, err == nil && day.Year() > 0 && day.Format(time.DateOnly) == value && calendar.isWorking(day)
}
