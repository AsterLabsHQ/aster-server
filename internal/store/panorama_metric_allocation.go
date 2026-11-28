package store

import (
	"context"
	"math/big"
	"strconv"
	"time"
)

const maxPanoramaMetricAllocationDays = 3660

type PanoramaMetricDateRange struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

type panoramaMetricScheduleDays struct {
	rowIndex   int
	start, end int64
	minutes    int
}

func allocatePanoramaMetricObjects(ctx context.Context, calendar TenantWorkCalendar, rows []panoramaMetricObjectRow,
	dateRange *PanoramaMetricDateRange,
) error {
	if dateRange == nil {
		for i := range rows {
			rows[i].AllocatedMinutes = nil
			if rows[i].EstimateMinutes != nil {
				value := strconv.Itoa(*rows[i].EstimateMinutes)
				rows[i].AllocatedMinutes = &value
			}
		}
		return ctx.Err()
	}
	windowStart, windowEnd, valid := panoramaMetricAllocationDates(dateRange.StartDate, dateRange.EndDate)
	if !valid || windowEnd-windowStart+1 > maxPanoramaMetricAllocationDays {
		return invalid("invalid_panorama_metric_date_range", "日期范围须填写有效的开始和结束日期，并限制在 3660 天内")
	}
	var schedules []panoramaMetricScheduleDays
	totals := make([]*big.Rat, len(rows))
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		row := &rows[i]
		row.AllocatedMinutes = nil
		var dated bool
		var err error
		schedules, dated, err = appendPanoramaMetricScheduleDays(ctx, schedules, i, *row, windowStart, windowEnd)
		if err != nil {
			return err
		}
		if dated {
			totals[i] = new(big.Rat)
		}
	}
	if err := sumPanoramaMetricAllocatedMinutes(ctx, calendar, schedules, totals, windowStart, windowEnd); err != nil {
		return err
	}
	for i, total := range totals {
		if total == nil {
			continue
		}
		value, err := formatPanoramaMetricFormulaValue(total)
		if err != nil {
			return err
		}
		rows[i].AllocatedMinutes = &value
	}
	return nil
}

func appendPanoramaMetricScheduleDays(ctx context.Context, schedules []panoramaMetricScheduleDays, rowIndex int,
	row panoramaMetricObjectRow, windowStart, windowEnd int64,
) ([]panoramaMetricScheduleDays, bool, error) {
	components := row.personalWorkloadSchedules
	workload := components != nil
	if !workload {
		components = []Schedule{{StartDate: row.PlannedStartDate, DueDate: row.PlannedDueDate, EstimateMinutes: row.EstimateMinutes}}
	}
	first := len(schedules)
	var dated, oversized bool
	for _, component := range components {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if component.EstimateMinutes == nil {
			continue
		}
		minutes := *component.EstimateMinutes
		start, end, valid := panoramaMetricAllocationDates(component.StartDate, component.DueDate)
		if !valid {
			if minutes > 0 {
				// A partial total would understate the work when a positive
				// component lacks a complete schedule.
				return schedules[:first], false, nil
			}
			continue
		}
		dated = true
		if start > windowEnd || end < windowStart {
			continue
		}
		if end-start+1 > maxPanoramaMetricAllocationDays && (minutes != 0 || !workload) {
			oversized = true
			continue
		}
		if minutes != 0 {
			schedules = append(schedules, panoramaMetricScheduleDays{rowIndex: rowIndex, start: start, end: end, minutes: minutes})
		}
	}
	if oversized {
		return nil, false, invalid("panorama_metric_allocation_range_limit", "参与分摊的排期超过 3660 天，请缩小查询范围或调整排期")
	}
	return schedules, dated, nil
}

func sumPanoramaMetricAllocatedMinutes(ctx context.Context, calendar TenantWorkCalendar, schedules []panoramaMetricScheduleDays,
	totals []*big.Rat, windowStart, windowEnd int64,
) error {
	if len(schedules) == 0 {
		return nil
	}
	firstDay, lastDay := schedules[0].start, schedules[0].end
	for _, schedule := range schedules[1:] {
		firstDay, lastDay = min(firstDay, schedule.start), max(lastDay, schedule.end)
	}
	// Every selected schedule intersects the bounded window, so the per-day
	// prefix spans at most 3*3660-2 days. Calendar rules are evaluated once per day.
	workingDays := make([]int64, lastDay-firstDay+2)
	evaluate := newWorkCalendarEvaluator(calendar)
	for day := firstDay; day <= lastDay; day++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		offset := day - firstDay
		workingDays[offset+1] = workingDays[offset]
		if evaluate.isWorking(time.Unix(day*86400, 0).UTC()) {
			workingDays[offset+1]++
		}
	}
	for _, schedule := range schedules {
		if err := ctx.Err(); err != nil {
			return err
		}
		start, end := schedule.start, schedule.end
		overlapStart, overlapEnd := max(start, windowStart), min(end, windowEnd)
		total := workingDays[end-firstDay+1] - workingDays[start-firstDay]
		overlap := workingDays[overlapEnd-firstDay+1] - workingDays[overlapStart-firstDay]
		if total == 0 {
			total, overlap = end-start+1, overlapEnd-overlapStart+1
		}
		allocated := new(big.Rat).SetFrac64(overlap, total)
		allocated.Mul(allocated, new(big.Rat).SetInt64(int64(schedule.minutes)))
		sum := totals[schedule.rowIndex]
		sum.Add(sum, allocated)
	}
	return nil
}

func panoramaMetricAllocationDates(start, end string) (int64, int64, bool) {
	from, fromErr := time.Parse(time.DateOnly, start)
	until, untilErr := time.Parse(time.DateOnly, end)
	if fromErr != nil || untilErr != nil || from.Year() < 1 || until.Year() < 1 || from.After(until) ||
		from.Format(time.DateOnly) != start || until.Format(time.DateOnly) != end {
		return 0, 0, false
	}
	return workCalendarDayNumber(from), workCalendarDayNumber(until), true
}
