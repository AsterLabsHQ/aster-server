package planning

import (
	"reflect"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestScheduleHolidayFingerprint(t *testing.T) {
	t.Run("no region", func(t *testing.T) {
		if scheduleHolidayContent(nil) != nil {
			t.Fatal("a calendar without a region must omit holiday content")
		}
	})
	want := &scheduleHolidayFingerprint{
		Years: []int{2026, 2027},
		Days:  []scheduleHolidayDay{{DayNumber: 20454, Working: false}, {DayNumber: 20456, Working: true}},
	}
	for _, tc := range []struct {
		name   string
		change func(*planningbiz.RegionalHolidayLookup)
		same   bool
	}{
		{"year and day order", func(h *planningbiz.RegionalHolidayLookup) {
			h.Years = map[int]bool{2026: true, 2027: true}
			h.Days = map[int64]planningbiz.RegionalHolidayEntry{20454: h.Days[20454], 20456: h.Days[20456]}
		}, true},
		{"rename", func(h *planningbiz.RegionalHolidayLookup) {
			h.Days[20454] = planningbiz.RegionalHolidayEntry{Name: "renamed"}
		}, true},
		{"change working", func(h *planningbiz.RegionalHolidayLookup) {
			h.Days[20456] = planningbiz.RegionalHolidayEntry{Working: false}
		}, false},
		{"add empty year", func(h *planningbiz.RegionalHolidayLookup) { h.Years[2028] = true }, false},
		{"remove empty year", func(h *planningbiz.RegionalHolidayLookup) { delete(h.Years, 2027) }, false},
		{"add day", func(h *planningbiz.RegionalHolidayLookup) { h.Days[20455] = planningbiz.RegionalHolidayEntry{} }, false},
		{"remove day", func(h *planningbiz.RegionalHolidayLookup) { delete(h.Days, 20454) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := &planningbiz.RegionalHolidayLookup{
				Years: map[int]bool{2027: true, 2026: true},
				Days:  map[int64]planningbiz.RegionalHolidayEntry{20456: {Working: true}, 20454: {Name: "holiday"}},
			}
			if got := scheduleHolidayContent(lookup); !reflect.DeepEqual(got, want) {
				t.Fatalf("unsorted content %+v, want %+v", got, want)
			}
			tc.change(lookup)
			if got := scheduleHolidayContent(lookup); reflect.DeepEqual(got, want) != tc.same {
				t.Fatalf("holiday content %+v, original %+v, want equal=%t", got, want, tc.same)
			}
		})
	}
}

func TestScheduleHolidayUndoFences(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fence func(recordPlanScheduleSnapshot) (string, error)
	}{
		{"single project", func(s recordPlanScheduleSnapshot) (string, error) { return s.undoFence(1, nil) }},
		{"cross project", func(s recordPlanScheduleSnapshot) (string, error) {
			return crossProjectPlanScheduleSnapshot{parts: []crossProjectPlanSchedulePart{{snapshot: s}}}.undoFence()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := &planningbiz.RegionalHolidayLookup{
				Years: map[int]bool{2026: true},
				Days:  map[int64]planningbiz.RegionalHolidayEntry{20454: {Name: "holiday"}},
			}
			snapshot := recordPlanScheduleSnapshot{calendar: planningbiz.TenantWorkCalendar{HolidayRegion: "CN", Holidays: lookup}}
			before, err := tc.fence(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			lookup.Days[20454] = planningbiz.RegionalHolidayEntry{Name: "renamed"}
			if after, err := tc.fence(snapshot); err != nil || after != before {
				t.Fatalf("rename changed the undo fence: %s, %v", after, err)
			}
			lookup.Days[20454] = planningbiz.RegionalHolidayEntry{Name: "renamed", Working: true}
			if after, err := tc.fence(snapshot); err != nil || after == before {
				t.Fatalf("working day change did not invalidate the undo fence: %s, %v", after, err)
			}
		})
	}
}
