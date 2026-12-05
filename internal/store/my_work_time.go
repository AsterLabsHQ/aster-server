package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"math/big"
	"time"

	"ones.local/backend/internal/authzsql"
)

type MyWorkTimeOverview struct {
	StartDate                 string            `json:"startDate"`
	EndDate                   string            `json:"endDate"`
	CalendarRevision          int64             `json:"calendarRevision"`
	StandardDailyMinutes      int               `json:"standardDailyMinutes"`
	DailyWorkTimeLimitMinutes *int              `json:"dailyWorkTimeLimitMinutes,omitempty"`
	TotalActualMinutes        int64             `json:"totalActualMinutes"`
	TotalStandardMinutes      int64             `json:"totalStandardMinutes"`
	EntryCount                int64             `json:"entryCount"`
	SaturationPercent         *string           `json:"saturationPercent,omitempty"`
	Days                      []MyWorkTimeDay   `json:"days"`
	Items                     []MyWorkTimeEntry `json:"items"`
	NextCursor                string            `json:"nextCursor,omitempty"`
}

type MyWorkTimeDay struct {
	WorkDate          string  `json:"workDate"`
	Working           bool    `json:"working"`
	ActualMinutes     int64   `json:"actualMinutes"`
	StandardMinutes   int64   `json:"standardMinutes"`
	EntryCount        int64   `json:"entryCount"`
	SaturationPercent *string `json:"saturationPercent,omitempty"`
}

type MyWorkTimeEntry struct {
	WorkTimeEntry
	ProjectName string `json:"projectName"`
	RecordTitle string `json:"recordTitle"`
}

// Own entries remain visible only while the member can currently read their
// project and record. Both the interval totals and the page use this scope.
var myWorkTimeVisibleEntries = ` FROM work_time_entries e
	JOIN records r ON ` + workTimeEntryRecordMatch + `
	JOIN active_projects p ON (p.tenant_id,p.id)=(e.tenant_id,e.project_id)
	JOIN project_members m ON (m.tenant_id,m.project_id,m.member_id)=(e.tenant_id,e.project_id,e.member_id)
	WHERE (e.tenant_id,e.member_id)=($1,$2) AND e.voided_at IS NULL
	AND e.work_date BETWEEN $3::text::date AND $4::text::date AND ` +
	authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("m.member_id"), authzsql.Ref("m.role='admin'"), authzsql.NotDeleted)

func (s *Store) MyWorkTime(ctx context.Context, actor Principal, input WorkTimeEntryListInput) (MyWorkTimeOverview, error) {
	if actor.IsApplication() {
		return MyWorkTimeOverview{}, applicationOperationForbidden()
	}
	start, _, days, err := workCalendarPreviewRange(input.StartDate, input.EndDate)
	if err != nil {
		return MyWorkTimeOverview{}, invalid("invalid_my_work_time_range", "个人工时总览须提供有效的起止日期，最多包含 366 天")
	}
	if err := normalizeWorkTimeEntryList(&input); err != nil {
		return MyWorkTimeOverview{}, err
	}
	encoded, err := json.Marshal([]string{"my_work_time", actor.TenantID, actor.MemberID, input.StartDate, input.EndDate})
	if err != nil {
		return MyWorkTimeOverview{}, err
	}
	scope := recordQueryChecksum(encoded)
	position, err := decodeWorkTimeEntryCursor(input.Cursor, scope)
	if err != nil {
		return MyWorkTimeOverview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MyWorkTimeOverview{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return MyWorkTimeOverview{}, err
	}
	calendar, err := s.loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return MyWorkTimeOverview{}, err
	}
	result := MyWorkTimeOverview{StartDate: input.StartDate, EndDate: input.EndDate, CalendarRevision: calendar.Revision,
		StandardDailyMinutes: calendar.StandardDailyMinutes, DailyWorkTimeLimitMinutes: calendar.DailyWorkTimeLimitMinutes}
	args := []any{actor.TenantID, actor.MemberID, input.StartDate, input.EndDate}
	if err := loadMyWorkTimeTotals(ctx, tx, args, calendar, start, days, &result); err != nil {
		return MyWorkTimeOverview{}, err
	}
	items, err := queryRows(ctx, tx, scanMyWorkTimeEntry, `SELECT `+workTimeEntryColumns+`,r.id,p.name,r.title`+
		myWorkTimeVisibleEntries+` AND (NULLIF($5,'') IS NULL OR (e.work_date,e.id)<(NULLIF($5,'')::date,NULLIF($6,'')::uuid))
		ORDER BY e.work_date DESC,e.id DESC LIMIT $7`, append(args, position.Date, position.ID, input.Limit+1)...)
	if err != nil {
		return MyWorkTimeOverview{}, err
	}
	result.Items = items
	if len(items) > input.Limit {
		result.Items = items[:input.Limit]
		result.NextCursor, err = encodeWorkTimeEntryCursor(scope, result.Items[input.Limit-1].WorkTimeEntry)
		if err != nil {
			return MyWorkTimeOverview{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return MyWorkTimeOverview{}, err
	}
	return result, nil
}

func scanMyWorkTimeEntry(row scanner) (MyWorkTimeEntry, error) {
	var item MyWorkTimeEntry
	err := scanWorkTimeEntryFields(row, &item.WorkTimeEntry, &item.RecordID, &item.ProjectName, &item.RecordTitle)
	return item, err
}

func loadMyWorkTimeTotals(ctx context.Context, tx *sql.Tx, args []any, calendar TenantWorkCalendar,
	start time.Time, days int, result *MyWorkTimeOverview,
) error {
	rows, err := queryRows(ctx, tx, func(row scanner) (MyWorkTimeDay, error) {
		var day MyWorkTimeDay
		err := row.Scan(&day.WorkDate, &day.ActualMinutes, &day.EntryCount)
		return day, err
	}, `SELECT COALESCE(to_char(e.work_date,'YYYY-MM-DD'),''),COALESCE(sum(e.minutes),0),count(*)`+
		myWorkTimeVisibleEntries+` GROUP BY GROUPING SETS ((),(e.work_date))`, args...)
	if err != nil {
		return err
	}
	byDate := make(map[string]MyWorkTimeDay, len(rows))
	for _, row := range rows {
		if row.WorkDate == "" {
			result.TotalActualMinutes, result.EntryCount = row.ActualMinutes, row.EntryCount
		} else {
			byDate[row.WorkDate] = row
		}
	}
	evaluate := newWorkCalendarEvaluator(calendar)
	result.Days = make([]MyWorkTimeDay, 0, days)
	for offset := 0; offset < days; offset++ {
		date := start.AddDate(0, 0, offset)
		workDate := date.Format(time.DateOnly)
		day := byDate[workDate]
		day.WorkDate, day.Working = workDate, evaluate.isWorking(date)
		if day.Working {
			day.StandardMinutes = int64(calendar.StandardDailyMinutes)
		}
		day.SaturationPercent, err = workTimeSaturationPercent(day.ActualMinutes, day.StandardMinutes)
		if err != nil {
			return err
		}
		result.TotalStandardMinutes += day.StandardMinutes
		result.Days = append(result.Days, day)
	}
	result.SaturationPercent, err = workTimeSaturationPercent(result.TotalActualMinutes, result.TotalStandardMinutes)
	return err
}

func workTimeSaturationPercent(actual, standard int64) (*string, error) {
	if standard == 0 {
		return nil, nil
	}
	percent := new(big.Rat).SetFrac64(actual, standard)
	percent.Mul(percent, big.NewRat(100, 1))
	value, err := formatPanoramaMetricFormulaValue(percent)
	if err != nil {
		return nil, err
	}
	return &value, nil
}
