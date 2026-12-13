package planning

import (
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

// Keep the activity IDs ordered by their fixture names for sorting assertions.
const (
	planFixtureRecordA         = "01961409-0ed9-720a-902a-000000000001"
	planFixtureRecordAfter     = "01961409-0ed9-720a-902a-000000000002"
	planFixtureRecordB         = "01961409-0ed9-720a-902a-000000000003"
	planFixtureRecordBefore    = "01961409-0ed9-720a-902a-000000000004"
	planFixtureRecordC         = "01961409-0ed9-720a-902a-000000000005"
	planFixtureRecordD         = "01961409-0ed9-720a-902a-000000000006"
	planFixtureRecordDated     = "01961409-0ed9-720a-902a-000000000007"
	planFixtureRecordDraft     = "01961409-0ed9-720a-902a-000000000008"
	planFixtureRecordDuration  = "01961409-0ed9-720a-902a-000000000009"
	planFixtureRecordE         = "01961409-0ed9-720a-902a-00000000000a"
	planFixtureRecordHidden    = "01961409-0ed9-720a-902a-00000000000b"
	planFixtureRecordKept      = "01961409-0ed9-720a-902a-00000000000c"
	planFixtureRecordLater     = "01961409-0ed9-720a-902a-00000000000d"
	planFixtureRecordLegacy    = "01961409-0ed9-720a-902a-00000000000e"
	planFixtureRecordMissing   = "01961409-0ed9-720a-902a-00000000000f"
	planFixtureRecordOrigin    = "01961409-0ed9-720a-902a-000000000010"
	planFixtureRecordOther     = "01961409-0ed9-720a-902a-000000000011"
	planFixtureRecordOverride  = "01961409-0ed9-720a-902a-000000000012"
	planFixtureRecordPartial   = "01961409-0ed9-720a-902a-000000000013"
	planFixtureRecordPreceding = "01961409-0ed9-720a-902a-000000000014"
	planFixtureRecordRelease   = "01961409-0ed9-720a-902a-000000000015"
	planFixtureRecordReview    = "01961409-0ed9-720a-902a-000000000016"
	planFixtureRecordRoot      = "01961409-0ed9-720a-902a-000000000017"
	planFixtureRecordSide      = "01961409-0ed9-720a-902a-000000000018"
	planFixtureRecordTail      = "01961409-0ed9-720a-902a-000000000019"
	planFixtureRecordTask      = "01961409-0ed9-720a-902a-00000000001a"
	planFixtureRecordUnrelated = "01961409-0ed9-720a-902a-00000000001b"
	planFixtureRecordVacuous   = "01961409-0ed9-720a-902a-00000000001c"
	planFixtureRecordWeekend   = "01961409-0ed9-720a-902a-00000000001d"
	planFixtureRecordY         = "01961409-0ed9-720a-902a-00000000001e"
	planFixtureRecordZ         = "01961409-0ed9-720a-902a-00000000001f"
)

func TestPlanRecordScheduleForward(t *testing.T) {
	minutes := 120
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordA, Kind: "task", Title: "Prepare", Schedule: &planningbiz.Schedule{StartDate: "2026-12-03", DueDate: "2026-12-07", EstimateMinutes: &minutes}},
		{ID: "node:" + planFixtureRecordRoot + ":b", Kind: "node", Title: "Review"},
		{ID: "record:" + planFixtureRecordC, Kind: "task", Title: "Document", Schedule: &planningbiz.Schedule{DueDate: "2026-12-07"}},
		{ID: "record:" + planFixtureRecordD, Kind: "task", Title: "Publish", Schedule: &planningbiz.Schedule{StartDate: "2026-12-14", DueDate: "2026-12-15"}},
		{ID: "record:" + planFixtureRecordE, Kind: "task", Title: "Join"},
	}
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-04"}, {Date: "2026-12-05", Working: true}}
	edges := []recordPlanScheduleEdge{
		{From: "record:" + planFixtureRecordA, To: "node:" + planFixtureRecordRoot + ":b", Kind: taskDependencyFinishToStart},
		{From: "node:" + planFixtureRecordRoot + ":b", To: "record:" + planFixtureRecordC, Kind: taskDependencyFinishToFinish},
		{From: "record:" + planFixtureRecordC, To: "record:" + planFixtureRecordD, Kind: taskDependencyFinishToStart},
		{From: "record:" + planFixtureRecordA, To: "record:" + planFixtureRecordE, Kind: taskDependencyFinishToStart},
		{From: "record:" + planFixtureRecordC, To: "record:" + planFixtureRecordE, Kind: taskDependencyFinishToStart},
	}
	items, err := planRecordSchedule(t.Context(), calendar, rows, edges, planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-12-04", Direction: "forward", FixedRowIDs: []string{"record:" + planFixtureRecordD},
		Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: "node:" + planFixtureRecordRoot + ":b", Workdays: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := []planningbiz.Schedule{
		{StartDate: "2026-12-05", DueDate: "2026-12-08", EstimateMinutes: &minutes},
		{StartDate: "2026-12-09", DueDate: "2026-12-10"},
		{StartDate: "2026-12-10", DueDate: "2026-12-10"},
		{StartDate: "2026-12-14", DueDate: "2026-12-15"},
		{StartDate: "2026-12-11", DueDate: "2026-12-11"},
	}
	for index, item := range items {
		if item.RowID != rows[index].ID || item.Title != rows[index].Title || item.Kind != rows[index].Kind ||
			!item.Current.Equal(rows[index].Schedule) || !item.Schedule.Equal(&expected[index]) {
			t.Errorf("item %d: got %+v, want dates %+v", index, item, expected[index])
		}
		if item.Fixed != (index == 3) || item.Changed != (index != 3) {
			t.Errorf("item %d: unexpected fixed or changed bits: %+v", index, item)
		}
	}
	if items[0].Workdays != 3 || items[1].Workdays != 2 || items[2].Workdays != 1 || items[3].Workdays != 0 {
		t.Fatalf("unexpected workday durations: %+v", items)
	}
}

func TestPlanRecordScheduleBackwardAndFixedConflict(t *testing.T) {
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordA, Kind: "task"},
		{ID: "node:" + planFixtureRecordRoot + ":b", Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-10"}},
		{ID: "record:" + planFixtureRecordC, Kind: "task"},
	}
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-04"}, {Date: "2026-12-05", Working: true}}
	edges := []recordPlanScheduleEdge{
		{From: "record:" + planFixtureRecordA, To: "node:" + planFixtureRecordRoot + ":b", Kind: taskDependencyFinishToStart},
		{From: "record:" + planFixtureRecordC, To: "node:" + planFixtureRecordRoot + ":b", Kind: taskDependencyFinishToFinish},
	}
	input := planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-12-12", Direction: "backward", FixedRowIDs: []string{"node:" + planFixtureRecordRoot + ":b"},
		Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: "record:" + planFixtureRecordA, Workdays: 2}, {RowID: "record:" + planFixtureRecordC, Workdays: 3}},
	}
	items, err := planRecordSchedule(t.Context(), calendar, rows, edges, input)
	if err != nil {
		t.Fatal(err)
	}
	if !items[0].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-05", DueDate: "2026-12-07"}) ||
		!items[1].Schedule.Equal(rows[1].Schedule) ||
		!items[2].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-10"}) {
		t.Fatalf("reverse FS and FF did not preserve dates and durations: %+v", items)
	}
	input.AnchorDate = "2026-12-09"
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")

	input.AnchorDate, input.Direction = "2026-12-07", "forward"
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
}

func TestPlanRecordScheduleDurationOverridesAndValidation(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	rows := []planningbiz.RecordPlanRow{{ID: "record:" + planFixtureRecordA, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2024-01-01", DueDate: "2026-12-31"}}}
	input := planningbiz.RecordPlanScheduleInput{AnchorDate: "2026-12-04", Direction: "forward"}
	_, err := planRecordSchedule(t.Context(), calendar, rows, nil, input)
	requirePlanScheduleError(t, err, "invalid_record_plan_schedule")
	input.Durations = []planningbiz.RecordPlanScheduleDuration{{RowID: "record:" + planFixtureRecordA, Workdays: 2}}
	items, err := planRecordSchedule(t.Context(), calendar, rows, nil, input)
	if err != nil || !items[0].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-07"}) {
		t.Fatalf("override should replace the old duration: %+v, %v", items, err)
	}
	input.Durations = []planningbiz.RecordPlanScheduleDuration{{RowID: "record:" + planFixtureRecordHidden, Workdays: 2}}
	_, err = planRecordSchedule(t.Context(), calendar, rows, nil, input)
	requirePlanScheduleError(t, err, "invalid_record_plan_schedule")
	input.Durations = nil
	input.FixedRowIDs = []string{"record:" + planFixtureRecordA}
	rows[0].Schedule = &planningbiz.Schedule{StartDate: "2026-12-05", DueDate: "2026-12-06"}
	_, err = planRecordSchedule(t.Context(), calendar, rows, nil, input)
	requirePlanScheduleError(t, err, "invalid_record_plan_schedule")
	input.FixedRowIDs = nil
	items, err = planRecordSchedule(t.Context(), calendar, rows, nil, input)
	if err != nil || items[0].Workdays != 1 || items[0].Schedule.DueDate != input.AnchorDate {
		t.Fatalf("all-nonworking historical interval should use one day: %+v, %v", items, err)
	}
	_, err = planRecordSchedule(t.Context(), calendar, rows,
		[]recordPlanScheduleEdge{{From: "record:" + planFixtureRecordA, To: "record:" + planFixtureRecordA, Kind: taskDependencyFinishToStart}}, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_cycle")
	_, err = planRecordSchedule(t.Context(), calendar, rows,
		[]recordPlanScheduleEdge{{From: "record:" + planFixtureRecordHidden, To: "record:" + planFixtureRecordA, Kind: taskDependencyFinishToStart}}, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_incomplete")
}

func TestPlanRecordScheduleBaselinePrecedence(t *testing.T) {
	baseline := 3
	rows := []planningbiz.RecordPlanRow{
		{ID: "node:" + planFixtureRecordRoot + ":unset", Kind: "node", BaseDurationWorkdays: &baseline},
		{ID: "record:" + planFixtureRecordPartial, Kind: "task", BaseDurationWorkdays: &baseline, Schedule: &planningbiz.Schedule{DueDate: "2026-12-07"}},
		{ID: "record:" + planFixtureRecordWeekend, Kind: "task", BaseDurationWorkdays: &baseline, Schedule: &planningbiz.Schedule{StartDate: "2026-12-05", DueDate: "2026-12-06"}},
		{ID: "record:" + planFixtureRecordDated, Kind: "task", BaseDurationWorkdays: &baseline, Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"}},
		{ID: "record:" + planFixtureRecordOverride, Kind: "task", BaseDurationWorkdays: &baseline, Schedule: &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{ID: "record:" + planFixtureRecordLegacy, Kind: "task"},
	}
	items, err := planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, nil, planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-12-04", Direction: "forward",
		Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: "record:" + planFixtureRecordOverride, Workdays: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := []struct {
		workdays int
		dueDate  string
	}{
		{3, "2026-12-08"}, {3, "2026-12-08"}, {3, "2026-12-08"},
		{1, "2026-12-04"}, {2, "2026-12-07"}, {1, "2026-12-04"},
	}
	for index, item := range items {
		if item.Workdays != expected[index].workdays || item.Schedule.DueDate != expected[index].dueDate {
			t.Errorf("%s: got %d workdays ending %s, want %+v", item.RowID, item.Workdays, item.Schedule.DueDate, expected[index])
		}
		if item.BaseDurationWorkdays != rows[index].BaseDurationWorkdays {
			t.Errorf("%s: baseline was lost from preview", item.RowID)
		}
	}
}

func TestPlanRecordScheduleDateRulesPreserveDurationInBothDirections(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-05", Working: true}, {Date: "2026-12-07"}}
	rows := []planningbiz.RecordPlanRow{{ID: "record:" + planFixtureRecordA, Kind: "task"}, {ID: "node:" + planFixtureRecordRoot + ":b", Kind: "node"}}
	for _, test := range []struct {
		name, sourceDate, targetDate string
		offset                       int
		forward, backward            planningbiz.Schedule
	}{
		{"start-to-start", "start", "start", 2,
			planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}, planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		{"finish-to-start", "finish", "start", 0,
			planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}, planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		{"finish-to-finish", "finish", "finish", 2,
			planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}, planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		{"start-to-finish", "start", "finish", 3,
			planningbiz.Schedule{StartDate: "2026-12-05", DueDate: "2026-12-08"}, planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-10"}},
		{"overlapping-finish-to-start", "finish", "start", -2,
			planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-05"}, planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			edges := []recordPlanScheduleEdge{testRecordPlanDateRule(rows[0].ID, test.sourceDate, rows[1].ID, test.targetDate, test.offset)}
			input := planningbiz.RecordPlanScheduleInput{
				AnchorDate: "2026-12-04", Direction: "forward",
				Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: rows[0].ID, Workdays: 2}, {RowID: rows[1].ID, Workdays: 2}},
			}
			forward, err := planRecordSchedule(t.Context(), calendar, rows, edges, input)
			if err != nil || !forward[1].Schedule.Equal(&test.forward) {
				t.Fatalf("forward = %+v, want target %+v, error = %v", forward, test.forward, err)
			}
			input.AnchorDate, input.Direction = "2026-12-11", "backward"
			backward, err := planRecordSchedule(t.Context(), calendar, rows, edges, input)
			if err != nil || !backward[0].Schedule.Equal(&test.backward) {
				t.Fatalf("backward = %+v, want source %+v, error = %v", backward, test.backward, err)
			}
		})
	}
}

func TestPlanRecordScheduleDateRulesJoinAndFixedConflict(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordA, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		{ID: "record:" + planFixtureRecordB, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{ID: "record:" + planFixtureRecordC, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
	}
	edges := []recordPlanScheduleEdge{
		testRecordPlanDateRule("record:"+planFixtureRecordA, "finish", "record:"+planFixtureRecordC, "start", -2),
		testRecordPlanDateRule("record:"+planFixtureRecordA, "start", "record:"+planFixtureRecordC, "finish", 5),
		{From: "record:" + planFixtureRecordB, To: "record:" + planFixtureRecordC, Kind: taskDependencyFinishToStart},
	}
	input := planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-12-04", Direction: "forward", FixedRowIDs: []string{"record:" + planFixtureRecordA, "record:" + planFixtureRecordB},
	}
	result, err := planRecordSchedule(t.Context(), calendar, rows, edges, input)
	expected := planningbiz.Schedule{StartDate: "2026-12-11", DueDate: "2026-12-14"}
	if err != nil || !result[2].Schedule.Equal(&expected) {
		t.Fatalf("merged forward bounds = %+v, want %+v, error = %v", result, expected, err)
	}
	input.FixedRowIDs = append(input.FixedRowIDs, "record:"+planFixtureRecordC)
	for _, direction := range []string{"forward", "backward"} {
		input.Direction = direction
		if direction == "backward" {
			input.AnchorDate = "2026-12-15"
		}
		_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
		requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
	}
}

func TestPlanRecordScheduleDateRulesAtCalendarLimits(t *testing.T) {
	calendar := planningbiz.TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5, 6, 7}}
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordA, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "0001-01-02", DueDate: "0001-01-02"}},
		{ID: "record:" + planFixtureRecordB, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "9999-12-30", DueDate: "9999-12-30"}},
	}
	edges := []recordPlanScheduleEdge{testRecordPlanDateRule("record:"+planFixtureRecordA, "start", "record:"+planFixtureRecordB, "start", -2)}
	input := planningbiz.RecordPlanScheduleInput{AnchorDate: "0001-01-01", Direction: "forward", FixedRowIDs: []string{"record:" + planFixtureRecordA}}
	result, err := planRecordSchedule(t.Context(), calendar, rows, edges, input)
	if err != nil {
		t.Fatal(err)
	}
	// Existing dates give record:b one workday, so the permissive bound leaves it on the anchor.
	if result[1].Schedule.StartDate != input.AnchorDate {
		t.Fatalf("forward start = %s, want %s", result[1].Schedule.StartDate, input.AnchorDate)
	}
	input = planningbiz.RecordPlanScheduleInput{AnchorDate: "9999-12-31", Direction: "backward", FixedRowIDs: []string{"record:" + planFixtureRecordB}}
	result, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	if err != nil || result[0].Schedule.DueDate != input.AnchorDate {
		t.Fatalf("backward = %+v, want anchor %s, error = %v", result, input.AnchorDate, err)
	}

	edges[0] = testRecordPlanDateRule("record:"+planFixtureRecordA, "finish", "record:"+planFixtureRecordB, "start", 0)
	input = planningbiz.RecordPlanScheduleInput{AnchorDate: "9999-12-29", Direction: "forward"}
	calendar = planningbiz.TenantWorkCalendar{Rules: []planningbiz.WorkCalendarRule{{Date: input.AnchorDate, Working: true}}}
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_out_of_range")
	input = planningbiz.RecordPlanScheduleInput{AnchorDate: "0001-01-01", Direction: "backward"}
	calendar.Rules[0].Date = input.AnchorDate
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_out_of_range")

	edges[0] = recordPlanScheduleEdge{From: "record:" + planFixtureRecordA, To: "record:" + planFixtureRecordB, Kind: taskDependencyFinishToStart}
	input.FixedRowIDs = []string{"record:" + planFixtureRecordA}
	rows[0].Schedule = &planningbiz.Schedule{StartDate: input.AnchorDate, DueDate: input.AnchorDate}
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
}

func testRecordPlanDateRule(source, sourceDate, target, targetDate string, offset int) recordPlanScheduleEdge {
	return recordPlanScheduleEdge{From: source, To: target, Rule: &planningbiz.RecordPlanDateRule{
		SourceRowID: source, SourceDate: sourceDate, TargetRowID: target, TargetDate: targetDate, OffsetWorkdays: offset,
	}}
}

func TestNormalizeRecordPlanScheduleInput(t *testing.T) {
	input := planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-12-04", Direction: "forward", FixedRowIDs: []string{"record:" + planFixtureRecordZ, "record:" + planFixtureRecordY},
		Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: "record:" + planFixtureRecordB, Workdays: 1}, {RowID: "record:" + planFixtureRecordA, Workdays: 2}},
	}
	normalized, err := normalizeRecordPlanScheduleInput(input)
	if err != nil || normalized.FixedRowIDs[0] != "record:"+planFixtureRecordY || normalized.Durations[0].RowID != "record:"+planFixtureRecordA ||
		input.FixedRowIDs[0] != "record:"+planFixtureRecordZ || input.Durations[0].RowID != "record:"+planFixtureRecordB {
		t.Fatalf("normalization must sort without mutating the request: %+v, %v", normalized, err)
	}
	input.FixedRowIDs = append(input.FixedRowIDs, "record:"+planFixtureRecordA)
	_, err = normalizeRecordPlanScheduleInput(input)
	requirePlanScheduleError(t, err, "invalid_record_plan_schedule")
}

func requirePlanScheduleError(t *testing.T, err error, code string) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Code != code {
		t.Fatalf("wanted %s, got %v", code, err)
	}
}
