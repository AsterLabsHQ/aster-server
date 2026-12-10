package store

import (
	"time"

	"ones.local/backend/internal/planningkit"
)

type Schedule = planningkit.Schedule

func normalizeSchedule(schedule *Schedule) (*Schedule, error) {
	if schedule == nil || (schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil) {
		return nil, nil
	}
	if !validScheduleDate(schedule.StartDate) || !validScheduleDate(schedule.DueDate) {
		return nil, invalid("invalid_schedule_date", "排期日期须为有效的 YYYY-MM-DD 日期")
	}
	if schedule.StartDate != "" && schedule.DueDate != "" && schedule.StartDate > schedule.DueDate {
		return nil, invalid("invalid_schedule_range", "截止日期不能早于开始日期")
	}
	if schedule.EstimateMinutes != nil && (*schedule.EstimateMinutes < 0 || *schedule.EstimateMinutes > 525600) {
		return nil, invalid("invalid_estimate_minutes", "预计工时须为 0 至 525600 分钟")
	}
	return schedule, nil
}

func validScheduleDate(value string) bool {
	if value == "" {
		return true
	}
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0 && date.Format(time.DateOnly) == value
}
