package planning

import (
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestPlanRecordNodeContainmentExactBoundaries(t *testing.T) {
	const target = "node:root:review"
	zero := 0
	saved := &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08", EstimateMinutes: &zero}
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-05", Working: true}}
	rows := map[string]planningbiz.RecordPlanRow{target: {ID: target, Kind: "node", Schedule: saved}}
	items, err := planRecordNodeContainment(t.Context(), calendar, rows, nil, target, []recordPlanNodeContainmentTask{
		{StartDate: "2026-12-05"}, {DueDate: "2026-12-09"}, {},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &planningbiz.Schedule{StartDate: "2026-12-05", DueDate: "2026-12-09", EstimateMinutes: &zero}
	if len(items) != 1 || !items[0].Changed || !items[0].Schedule.Equal(want) || items[0].Workdays != 4 ||
		!items[0].Current.Equal(saved) || saved.StartDate != "2026-12-07" || saved.DueDate != "2026-12-08" {
		t.Fatalf("containment must widen only the scheduled node and preserve zero effort: %+v", items)
	}

	rows[target] = planningbiz.RecordPlanRow{ID: target, Kind: "node"}
	items, err = planRecordNodeContainment(t.Context(), calendar, rows, nil, target, []recordPlanNodeContainmentTask{{}})
	if err != nil || len(items) != 1 || items[0].Changed || items[0].Schedule != (planningbiz.Schedule{}) {
		t.Fatalf("undated tasks must leave the unscheduled node unchanged: %+v %v", items, err)
	}
	item, err := planRecordNodeContainment(t.Context(), calendar, rows, nil, target, []recordPlanNodeContainmentTask{{DueDate: "2026-12-09"}})
	if err != nil || len(item) != 1 || !item[0].Changed || item[0].Schedule.StartDate != "" || item[0].Schedule.DueDate != "2026-12-09" {
		t.Fatalf("only the known boundary should be filled: %+v %v", item, err)
	}
	rows[target] = planningbiz.RecordPlanRow{ID: target, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07"}}
	_, err = planRecordNodeContainment(t.Context(), calendar, rows, nil, target, []recordPlanNodeContainmentTask{{DueDate: "2026-12-05"}})
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
}

func TestPlanRecordNodeContainmentFixedConstraints(t *testing.T) {
	const target, other = "node:root:review", "record:gate"
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-11"}, {Date: "2026-12-12", Working: true}}
	rows := map[string]planningbiz.RecordPlanRow{
		target: {ID: target, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-09"}},
		other:  {ID: other, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-12"}},
	}
	successor := []recordPlanScheduleEdge{{From: target, To: other, Kind: taskDependencyFinishToStart}}
	tasks := []recordPlanNodeContainmentTask{{DueDate: "2026-12-10"}}
	if _, err := planRecordNodeContainment(t.Context(), calendar, rows, successor, target, tasks); err != nil {
		t.Fatalf("fixed date on an exceptional workday should satisfy the link: %v", err)
	}
	rows[other] = planningbiz.RecordPlanRow{ID: other, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-11"}}
	_, err := planRecordNodeContainment(t.Context(), calendar, rows, successor, target, tasks)
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")

	rows[other] = planningbiz.RecordPlanRow{ID: other, Kind: "task"}
	if _, err := planRecordNodeContainment(t.Context(), calendar, rows, successor, target, tasks); err != nil {
		t.Fatalf("unscheduled successors should retain unset dates: %v", err)
	}
	predecessor := []recordPlanScheduleEdge{{From: other, To: target, Kind: taskDependencyFinishToStart}}
	_, err = planRecordNodeContainment(t.Context(), calendar, rows, predecessor, target, []recordPlanNodeContainmentTask{{StartDate: "2026-12-04"}})
	requirePlanScheduleError(t, err, "record_plan_schedule_change_boundary_required")
	if _, err := planRecordNodeContainment(t.Context(), calendar, rows, predecessor, target, tasks); err != nil {
		t.Fatalf("expanding a different boundary should retain the incoming state: %v", err)
	}
}
