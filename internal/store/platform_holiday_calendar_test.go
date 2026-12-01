package store

import (
	"encoding/json"
	"io/fs"
	"testing"
	"time"
)

func TestBuiltinHolidayCalendarsAreValid(t *testing.T) {
	entries, err := fs.ReadDir(builtinHolidayCalendars, "builtin_holidays")
	if err != nil {
		t.Fatalf("read builtin holidays: %v", err)
	}
	found := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		raw, err := builtinHolidayCalendars.ReadFile("builtin_holidays/" + entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		var doc builtinHolidayCalendarFile
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		region, year, days, err := normalizeHolidayCalendarInput(doc.Region, doc.Year, ReplaceHolidayCalendarInput{Days: doc.Days})
		if err != nil {
			t.Fatalf("validate %s: %v", entry.Name(), err)
		}
		if len(days) == 0 {
			t.Fatalf("%s has no holiday days", entry.Name())
		}
		found[entry.Name()] = true
		if region != "CN" || (year != 2026 && year != 2027) {
			t.Errorf("unexpected builtin holiday calendar %s: %s %d", entry.Name(), region, year)
		}
	}
	for _, required := range []string{"CN-2026.json", "CN-2027.json"} {
		if !found[required] {
			t.Errorf("missing builtin holiday file %s", required)
		}
	}

	// Verify CN-2027 against State Council Notice (2026) No. 10.
	raw2027, err := builtinHolidayCalendars.ReadFile("builtin_holidays/CN-2027.json")
	if err != nil {
		t.Fatalf("read CN-2027.json: %v", err)
	}
	var doc2027 builtinHolidayCalendarFile
	if err := json.Unmarshal(raw2027, &doc2027); err != nil {
		t.Fatalf("parse CN-2027.json: %v", err)
	}
	byDate2027 := make(map[string]HolidayCalendarDay, len(doc2027.Days))
	for _, day := range doc2027.Days {
		byDate2027[day.Date] = day
	}
	if len(doc2027.Days) != 34 {
		t.Fatalf("CN-2027 should have 34 entries per official notice, got %d", len(doc2027.Days))
	}
	// Spring Festival: Feb 5..13 rest (9 days), Jan 31 & Feb 14 working.
	if d, ok := byDate2027["2027-02-13"]; !ok || d.Working || d.Name != "春节" {
		t.Fatalf("CN-2027 missing Spring Festival day 2027-02-13: %+v", d)
	}
	// Dragon Boat Festival: only Jun 9 rest, no comp workday on Jun 6 and no rest on Jun 10/11.
	if d, ok := byDate2027["2027-06-09"]; !ok || d.Working || d.Name != "端午节" {
		t.Fatalf("CN-2027 missing Dragon Boat day 2027-06-09: %+v", d)
	}
	for _, absent := range []string{"2027-06-06", "2027-06-10", "2027-06-11"} {
		if d, ok := byDate2027[absent]; ok {
			t.Fatalf("CN-2027 must not include %s per official notice, got %+v", absent, d)
		}
	}
}

func TestWorkCalendarEvaluatorPrecedence(t *testing.T) {
	parse := func(text string) time.Time {
		d, err := time.Parse(time.DateOnly, text)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	calendar := TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		HolidayRegion:   "CN",
		Rules: []WorkCalendarRule{
			{Date: "2026-10-01", Working: true},  // overrides holiday rest
			{Date: "2026-10-10", Working: false}, // overrides holiday comp workday
		},
		holidays: &regionalHolidayLookup{
			years: map[int]bool{2026: true},
			days: map[int64]regionalHolidayEntry{
				workCalendarDayNumber(parse("2026-10-01")): {working: false, name: "国庆节"},
				workCalendarDayNumber(parse("2026-10-02")): {working: false, name: "国庆节"},
				workCalendarDayNumber(parse("2026-10-10")): {working: true, name: "国庆节调休"},
				workCalendarDayNumber(parse("2026-09-20")): {working: true, name: "国庆节调休"},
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
		{"2026-09-20", true, "holiday", "国庆节调休"},  // Sunday comp workday
		{"2026-09-30", true, "weekday", ""},       // normal Wednesday
		{"2026-10-01", true, "rule", ""},          // tenant rule overrides National Day
		{"2026-10-02", false, "holiday", "国庆节"},   // National Day rest
		{"2026-10-10", false, "rule", ""},         // tenant rule overrides comp workday
		{"2026-10-11", false, "weekday", ""},      // normal Sunday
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
