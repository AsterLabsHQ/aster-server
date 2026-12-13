package planning

import (
	"testing"
	"time"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestWorkCalendarEvaluatorPrecedence(t *testing.T) {
	parse := func(text string) time.Time {
		d, err := time.Parse(time.DateOnly, text)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	calendar := planningbiz.TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		HolidayRegion:   "CN",
		Rules: []planningbiz.WorkCalendarRule{
			{Date: "2026-10-01", Working: true},  // overrides holiday rest
			{Date: "2026-10-10", Working: false}, // overrides holiday comp workday
		},
		Holidays: &planningbiz.RegionalHolidayLookup{
			Years: map[int]bool{2026: true},
			Days: map[int64]planningbiz.RegionalHolidayEntry{
				planningbiz.WorkCalendarDayNumber(parse("2026-10-01")): {Working: false, Name: "国庆节"},
				planningbiz.WorkCalendarDayNumber(parse("2026-10-02")): {Working: false, Name: "国庆节"},
				planningbiz.WorkCalendarDayNumber(parse("2026-10-10")): {Working: true, Name: "国庆节调休"},
				planningbiz.WorkCalendarDayNumber(parse("2026-09-20")): {Working: true, Name: "国庆节调休"},
			},
		},
	}
	eval := newWorkCalendarEvaluator(calendar)
	cases := []struct {
		date        string
		wantWorking bool
		wantSource  string
		wantName    string
	}{
		{"2026-09-20", true, "holiday", "国庆节调休"}, // Sunday comp workday
		{"2026-09-30", true, "weekday", ""},      // normal Wednesday
		{"2026-10-01", true, "rule", ""},         // tenant rule overrides National Day
		{"2026-10-02", false, "holiday", "国庆节"},  // National Day rest
		{"2026-10-10", false, "rule", ""},        // tenant rule overrides comp workday
		{"2026-10-11", false, "weekday", ""},     // normal Sunday
	}
	for _, tc := range cases {
		working, source, name := eval.evaluateDay(parse(tc.date))
		if working != tc.wantWorking || source != tc.wantSource || name != tc.wantName {
			t.Errorf("%s: got (%t, %q, %q), want (%t, %q, %q)",
				tc.date, working, source, name, tc.wantWorking, tc.wantSource, tc.wantName)
		}
		if eval.isWorking(parse(tc.date)) != tc.wantWorking {
			t.Errorf("%s: isWorking diverged from evaluateDay", tc.date)
		}
	}
}
