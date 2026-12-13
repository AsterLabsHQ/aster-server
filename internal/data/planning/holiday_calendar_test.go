package planning

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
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
		region, year, days, err := planningbiz.NormalizeHolidayCalendarInput(doc.Region, doc.Year, planningbiz.ReplaceHolidayCalendarInput{Days: doc.Days})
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
	byDate2027 := make(map[string]planningbiz.HolidayCalendarDay, len(doc2027.Days))
	for _, day := range doc2027.Days {
		byDate2027[day.Date] = day
	}
	if len(doc2027.Days) != 34 {
		t.Fatalf("CN-2027 should have 34 entries per official notice, got %d", len(doc2027.Days))
	}
	if d, ok := byDate2027["2027-02-13"]; !ok || d.Working || d.Name != "春节" {
		t.Fatalf("CN-2027 missing Spring Festival day 2027-02-13: %+v", d)
	}
	if d, ok := byDate2027["2027-06-09"]; !ok || d.Working || d.Name != "端午节" {
		t.Fatalf("CN-2027 missing Dragon Boat day 2027-06-09: %+v", d)
	}
	for _, absent := range []string{"2027-06-06", "2027-06-10", "2027-06-11"} {
		if d, ok := byDate2027[absent]; ok {
			t.Fatalf("CN-2027 must not include %s per official notice, got %+v", absent, d)
		}
	}
}

func TestNormalizeHolidayCalendarInputValidation(t *testing.T) {
	validDay := planningbiz.HolidayCalendarDay{Date: "2028-01-01", Working: false, Name: "元旦"}
	region, year, days, err := planningbiz.NormalizeHolidayCalendarInput(" CN-HK ", 2028, planningbiz.ReplaceHolidayCalendarInput{
		Days: []planningbiz.HolidayCalendarDay{
			{Date: "2028-10-01", Working: false, Name: " 国庆节 "},
			validDay,
		},
	})
	if err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	if region != "CN-HK" || year != 2028 || len(days) != 2 || days[0].Date != "2028-01-01" || days[1].Name != "国庆节" {
		t.Fatalf("unexpected normalized output: %s %d %+v", region, year, days)
	}

	cases := []struct {
		name     string
		region   string
		year     int
		days     []planningbiz.HolidayCalendarDay
		wantCode string
	}{
		{"lowercase region", "cn", 2028, []planningbiz.HolidayCalendarDay{validDay}, errs.CodeInvalidHolidayRegion},
		{"year too low", "CN", 1969, []planningbiz.HolidayCalendarDay{validDay}, errs.CodeInvalidHolidayYear},
		{"year too high", "CN", 2101, []planningbiz.HolidayCalendarDay{validDay}, errs.CodeInvalidHolidayYear},
		{"cross-year date", "CN", 2028, []planningbiz.HolidayCalendarDay{{Date: "2027-12-31", Name: "跨年"}}, errs.CodeInvalidHolidayCalendar},
		{"invalid date", "CN", 2028, []planningbiz.HolidayCalendarDay{{Date: "2028-02-30", Name: "无效"}}, errs.CodeInvalidHolidayCalendar},
		{"empty name", "CN", 2028, []planningbiz.HolidayCalendarDay{{Date: "2028-01-01", Name: "  "}}, errs.CodeInvalidHolidayCalendar},
		{"duplicate date", "CN", 2028, []planningbiz.HolidayCalendarDay{validDay, {Date: "2028-01-01", Working: true, Name: "重复"}}, errs.CodeDuplicateHolidayDate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := planningbiz.NormalizeHolidayCalendarInput(tc.region, tc.year, planningbiz.ReplaceHolidayCalendarInput{Days: tc.days})
			domainErr, ok := errs.As(err)
			if !ok || domainErr.Status != http.StatusBadRequest || domainErr.Code != tc.wantCode {
				t.Fatalf("got err=%v, want 400 %s", err, tc.wantCode)
			}
		})
	}
}
