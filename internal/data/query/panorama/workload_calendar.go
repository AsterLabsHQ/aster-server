package panorama

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strconv"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
)

const maxPanoramaMetricAllocationDays = 3660

func defaultTenantWorkCalendar() tenantWorkCalendar {
	return tenantWorkCalendar{
		WorkingWeekdays:      []int{1, 2, 3, 4, 5},
		Rules:                []workCalendarRule{},
		StandardDailyMinutes: panoramaquery.DefaultTenantStandardMinutes,
	}
}

type RegionalHolidayReader func(context.Context, *sql.Tx, string) (*planningbiz.RegionalHolidayLookup, error)

func loadTenantWorkCalendar(ctx context.Context, tx *sql.Tx, tenantID string, readers ...RegionalHolidayReader) (tenantWorkCalendar, error) {
	var calendar tenantWorkCalendar
	var settings []byte
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT revision, settings FROM tenant_work_calendar_revisions
		WHERE tenant_id = $1 ORDER BY revision DESC LIMIT 1`, tenantID).Scan(&revision, &settings)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultTenantWorkCalendar(), nil
	}
	if err != nil {
		return tenantWorkCalendar{}, err
	}
	if err := json.Unmarshal(settings, &calendar); err != nil {
		return tenantWorkCalendar{}, err
	}
	if calendar.StandardDailyMinutes == 0 {
		calendar.StandardDailyMinutes = panoramaquery.DefaultTenantStandardMinutes
	}
	calendar.Revision = revision
	if calendar.HolidayRegion != "" {
		read := planning.LoadRegionalHolidayLookupTx
		if len(readers) != 0 && readers[0] != nil {
			read = readers[0]
		}
		calendar.holidays, err = read(ctx, tx, calendar.HolidayRegion)
		if err != nil {
			return tenantWorkCalendar{}, err
		}
	}
	return calendar, nil
}

func workCalendarPreviewRange(first, last string) (time.Time, time.Time, int, error) {
	if first != "" && last != "" && validScheduleDate(first) && validScheduleDate(last) {
		start, _ := time.Parse(time.DateOnly, first)
		end, _ := time.Parse(time.DateOnly, last)
		count := workCalendarDayNumber(end) - workCalendarDayNumber(start) + 1
		if count >= 1 && count <= 366 {
			return start, end, int(count), nil
		}
	}
	return time.Time{}, time.Time{}, 0, errs.Invalid("invalid_work_calendar_range", "预览日期须按先后顺序填写，且范围为 1 至 366 天")
}

type evaluatedWorkCalendarRule struct {
	start, end int64
	repeat     int64
	bounded    bool
	working    bool
}

type workCalendarEvaluator struct {
	weekdays [8]bool
	rules    []evaluatedWorkCalendarRule
	holidays *planningbiz.RegionalHolidayLookup
}

func newWorkCalendarEvaluator(calendar tenantWorkCalendar) workCalendarEvaluator {
	evaluate := workCalendarEvaluator{
		rules:    make([]evaluatedWorkCalendarRule, 0, len(calendar.Rules)),
		holidays: calendar.holidays,
	}
	for _, day := range calendar.WorkingWeekdays {
		evaluate.weekdays[day] = true
	}
	for _, rule := range calendar.Rules {
		start, _ := time.Parse(time.DateOnly, rule.Date)
		end, _ := time.Parse(time.DateOnly, rule.UntilDate)
		evaluate.rules = append(evaluate.rules, evaluatedWorkCalendarRule{
			start: workCalendarDayNumber(start), end: workCalendarDayNumber(end),
			repeat: int64(rule.RepeatEveryDays), bounded: rule.UntilDate != "", working: rule.Working,
		})
	}
	return evaluate
}

func (calendar workCalendarEvaluator) evaluateDay(day time.Time) (bool, string, string) {
	number := workCalendarDayNumber(day)
	for _, rule := range calendar.rules {
		delta := number - rule.start
		if delta < 0 || (rule.bounded && number > rule.end) {
			continue
		}
		if delta == 0 || (rule.repeat > 0 && delta%rule.repeat == 0) {
			return rule.working, "rule", ""
		}
	}
	if entry, ok := calendar.holidays.Find(number); ok {
		return entry.Working, "holiday", entry.Name
	}
	return calendar.weekdays[(int(day.Weekday())+6)%7+1], "weekday", ""
}

func (calendar workCalendarEvaluator) isWorking(day time.Time) bool {
	working, _, _ := calendar.evaluateDay(day)
	return working
}

func workCalendarDayNumber(day time.Time) int64 {
	return planningbiz.WorkCalendarDayNumber(day)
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

type panoramaMetricScheduleDays struct {
	rowIndex   int
	start, end int64
	minutes    int
}

func allocatePanoramaMetricObjects(ctx context.Context, calendar tenantWorkCalendar, rows []panoramaMetricObjectRow,
	dateRange *panoramaquery.MetricDateRange,
) error {
	if dateRange == nil {
		for i := range rows {
			rows[i].allocatedMinutes = nil
			if rows[i].estimateMinutes != nil {
				value := strconv.Itoa(*rows[i].estimateMinutes)
				rows[i].allocatedMinutes = &value
			}
		}
		return ctx.Err()
	}
	windowStart, windowEnd, valid := panoramaMetricAllocationDates(dateRange.StartDate, dateRange.EndDate)
	if !valid || windowEnd-windowStart+1 > maxPanoramaMetricAllocationDays {
		return errs.Invalid("invalid_panorama_metric_date_range", "日期范围须填写有效的开始和结束日期，并限制在 3660 天内")
	}
	var schedules []panoramaMetricScheduleDays
	totals := make([]*big.Rat, len(rows))
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		row := &rows[i]
		row.allocatedMinutes = nil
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
		rows[i].allocatedMinutes = &value
	}
	return nil
}

func appendPanoramaMetricScheduleDays(ctx context.Context, schedules []panoramaMetricScheduleDays, rowIndex int,
	row panoramaMetricObjectRow, windowStart, windowEnd int64,
) ([]panoramaMetricScheduleDays, bool, error) {
	components := row.personalWorkloadSchedules
	workload := components != nil
	if !workload {
		components = []itemSchedule{{StartDate: row.plannedStartDate, DueDate: row.plannedDueDate, EstimateMinutes: row.estimateMinutes}}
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
		return nil, false, errs.Invalid("panorama_metric_allocation_range_limit", "参与分摊的排期超过 3660 天，请缩小查询范围或调整排期")
	}
	return schedules, dated, nil
}

func sumPanoramaMetricAllocatedMinutes(ctx context.Context, calendar tenantWorkCalendar, schedules []panoramaMetricScheduleDays,
	totals []*big.Rat, windowStart, windowEnd int64,
) error {
	if len(schedules) == 0 {
		return nil
	}
	firstDay, lastDay := schedules[0].start, schedules[0].end
	for _, schedule := range schedules[1:] {
		firstDay, lastDay = min(firstDay, schedule.start), max(lastDay, schedule.end)
	}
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

func allocatePanoramaWorkloadTimelineRows(ctx context.Context, calendar tenantWorkCalendar, rows []panoramaMetricObjectRow,
	window panoramaquery.MetricDateRange,
) error {
	projected := slices.Clone(rows)
	outside := func(part itemSchedule) bool { return panoramaWorkloadTimelineComponentOutsideWindow(part, window) }
	for i := range projected {
		if err := ctx.Err(); err != nil {
			return err
		}
		parts := projected[i].personalWorkloadSchedules
		if slices.ContainsFunc(parts, outside) {
			// The renderer still needs the original parts and trailing residual
			// provenance. Exclude proven-disjoint work only during allocation.
			projected[i].personalWorkloadSchedules = slices.DeleteFunc(slices.Clone(parts), outside)
		}
	}
	if err := allocatePanoramaMetricObjects(ctx, calendar, projected, &window); err != nil {
		return err
	}
	for i := range rows {
		rows[i].allocatedMinutes = projected[i].allocatedMinutes
	}
	return nil
}

func panoramaWorkloadTimelineDays(window panoramaquery.MetricDateRange, calendar tenantWorkCalendar) []panoramaquery.WorkCalendarDay {
	start, end, count, err := workCalendarPreviewRange(window.StartDate, window.EndDate)
	if err != nil {
		return []panoramaquery.WorkCalendarDay{}
	}
	days := make([]panoramaquery.WorkCalendarDay, 0, count)
	evaluate := newWorkCalendarEvaluator(calendar)
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		days = append(days, panoramaquery.WorkCalendarDay{Date: day.Format(time.DateOnly), Working: evaluate.isWorking(day)})
	}
	return days
}
