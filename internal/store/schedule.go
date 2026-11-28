package store

import "time"

type Schedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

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

func (schedule *Schedule) columns() (string, string, *int) {
	if schedule == nil {
		return "", "", nil
	}
	return schedule.StartDate, schedule.DueDate, schedule.EstimateMinutes
}

func (schedule *Schedule) equal(other *Schedule) bool {
	if schedule == nil || other == nil {
		return schedule == other
	}
	if schedule.StartDate != other.StartDate || schedule.DueDate != other.DueDate {
		return false
	}
	if schedule.EstimateMinutes == nil || other.EstimateMinutes == nil {
		return schedule.EstimateMinutes == other.EstimateMinutes
	}
	return *schedule.EstimateMinutes == *other.EstimateMinutes
}
