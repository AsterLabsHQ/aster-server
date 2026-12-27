package planning

import (
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestNormalizeMemberWorkTimeInput(t *testing.T) {
	week := []MemberWorkTimeWeekday{{Weekday: 7, Minutes: 1}, {Weekday: 1, Minutes: 1440}, {Weekday: 4, Minutes: 360}}
	leave := []MemberWorkTimeAbsence{
		{StartDate: "2026-06-04", EndDate: "2026-06-05", Minutes: 180},
		{StartDate: "2024-01-01", EndDate: "2024-12-31", Minutes: 0},
		{StartDate: "2026-06-01", EndDate: "2026-06-03", Minutes: 1440},
	}
	got, err := NormalizeMemberWorkTimeInput(ReplaceMemberWorkTimeInput{
		WorkingWeekdays: week, Absences: leave, ExpectedRevision: 5,
	})
	if err != nil || got.ExpectedRevision != 5 ||
		!slices.Equal(got.WorkingWeekdays, []MemberWorkTimeWeekday{week[1], week[2], week[0]}) ||
		!slices.Equal(got.Absences, []MemberWorkTimeAbsence{leave[1], leave[2], leave[0]}) {
		t.Fatalf("normalizing weekdays, adjacent absences and a leap year: %+v, %v", got, err)
	}
	week[0].Minutes, leave[0].Minutes = 2, 10
	if got.WorkingWeekdays[2].Minutes != 1 || got.Absences[2].Minutes != 180 {
		t.Fatal("normalized work time shares storage with the request")
	}

	empty := ReplaceMemberWorkTimeInput{WorkingWeekdays: []MemberWorkTimeWeekday{}, Absences: []MemberWorkTimeAbsence{}}
	got, err = NormalizeMemberWorkTimeInput(empty)
	if err != nil || got.WorkingWeekdays == nil || got.Absences == nil {
		t.Fatalf("explicit empty lists: %+v, %v", got, err)
	}
	full := empty
	for day := 1; day <= 7; day++ {
		full.WorkingWeekdays = append(full.WorkingWeekdays, MemberWorkTimeWeekday{Weekday: day, Minutes: day})
	}
	base := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	many := make([]MemberWorkTimeAbsence, 201)
	for i := range many {
		date := base.AddDate(0, 0, i).Format(time.DateOnly)
		many[i] = MemberWorkTimeAbsence{StartDate: date, EndDate: date}
	}
	full.Absences = many[:200]
	if _, err := NormalizeMemberWorkTimeInput(full); err != nil {
		t.Fatalf("seven days and 200 absences: %v", err)
	}
	for _, tc := range []struct {
		name  string
		input ReplaceMemberWorkTimeInput
	}{
		{"negative revision", ReplaceMemberWorkTimeInput{ExpectedRevision: -1, WorkingWeekdays: empty.WorkingWeekdays, Absences: empty.Absences}},
		{"missing weekdays", ReplaceMemberWorkTimeInput{Absences: empty.Absences}},
		{"missing absences", ReplaceMemberWorkTimeInput{WorkingWeekdays: empty.WorkingWeekdays}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NormalizeMemberWorkTimeInput(tc.input); !errs.HasCode(err, CodeInvalidMemberWorkTime) {
				t.Fatalf("got %v", err)
			}
		})
	}
	for _, weekdays := range [][]MemberWorkTimeWeekday{
		{{Weekday: 0, Minutes: 120}}, {{Weekday: 8, Minutes: 120}},
		{{Weekday: 1, Minutes: -1}}, {{Weekday: 1, Minutes: 0}}, {{Weekday: 1, Minutes: 1441}},
		{{Weekday: 2, Minutes: 300}, {Weekday: 2, Minutes: 300}},
		{{Weekday: 7, Minutes: 1}, {Weekday: 1, Minutes: 60}, {Weekday: 7, Minutes: 90}},
		append(full.WorkingWeekdays, MemberWorkTimeWeekday{Weekday: 1, Minutes: 1}),
	} {
		input := empty
		input.WorkingWeekdays = weekdays
		if _, err := NormalizeMemberWorkTimeInput(input); !errs.HasCode(err, CodeInvalidMemberWorkTime) {
			t.Errorf("weekdays %+v: got %v", weekdays, err)
		}
	}
	for _, absences := range [][]MemberWorkTimeAbsence{
		many,
		{{StartDate: "", EndDate: "2026-06-01"}},
		{{StartDate: "2026-02-30", EndDate: "2026-03-01"}},
		{{StartDate: "2026-06-05", EndDate: "2026-06-04"}},
		{{StartDate: "2024-01-01", EndDate: "2025-01-01"}},
		{{StartDate: "2026-06-01", EndDate: "2026-06-01", Minutes: -1}},
		{{StartDate: "2026-06-01", EndDate: "2026-06-01", Minutes: 1441}},
		{{StartDate: "2026-06-03", EndDate: "2026-06-05"}, {StartDate: "2026-06-01", EndDate: "2026-06-03"}},
		{{StartDate: "2026-06-01", EndDate: "2026-06-05"}, {StartDate: "2026-06-02", EndDate: "2026-06-03", Minutes: 120}},
	} {
		input := empty
		input.Absences = absences
		if _, err := NormalizeMemberWorkTimeInput(input); !errs.HasCode(err, CodeInvalidMemberWorkTime) {
			t.Errorf("absences %+v: got %v", absences, err)
		}
	}
}

func TestMemberAvailableMinutes(t *testing.T) {
	week := &MemberWorkTime{
		WorkingWeekdays: []MemberWorkTimeWeekday{
			{Weekday: 1, Minutes: 600}, {Weekday: 4, Minutes: 120}, {Weekday: 5, Minutes: 360}, {Weekday: 7, Minutes: 90},
		},
		Absences: []MemberWorkTimeAbsence{
			{StartDate: "2026-12-28", EndDate: "2026-12-28", Minutes: 0},
			{StartDate: "2026-12-31", EndDate: "2027-01-03", Minutes: 180},
		},
	}
	org := &MemberWorkTime{WorkingWeekdays: []MemberWorkTimeWeekday{}, Absences: week.Absences}
	for _, tc := range []struct {
		name     string
		date     string
		working  bool
		personal *MemberWorkTime
		want     int
	}{
		{"no settings", "2026-12-28", true, nil, 480},
		{"empty week with absence", "2026-12-28", true, org, 0},
		{"empty week on regular day", "2026-12-29", true, org, 480},
		{"unlisted day", "2026-12-30", true, week, 0},
		{"Thursday below cap", "2026-12-31", true, week, 120},
		{"Friday above cap", "2027-01-01", true, week, 180},
		{"holiday during absence", "2027-01-01", false, week, 0},
		{"unlisted makeup day", "2027-01-02", true, week, 0},
		{"Sunday is seven", "2027-01-03", true, week, 90},
		{"Sunday off", "2027-01-03", false, week, 0},
		{"Monday after absence", "2027-01-04", true, week, 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MemberAvailableMinutes(tc.date, tc.working, 480, tc.personal); got != tc.want {
				t.Errorf("got %d minutes, want %d", got, tc.want)
			}
		})
	}
}
