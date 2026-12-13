package planning

import (
	"reflect"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func dynamicMinutes(minutes int) *int { return &minutes }

func addDynamicTask(t *testing.T, inputs *recordNodeDynamicInputs, schedule planningbiz.Schedule, assignees ...string) {
	t.Helper()
	if err := inputs.addTask(schedule, assignees); err != nil {
		t.Fatal(err)
	}
}

func TestRecordNodeDynamicPlanOwnerFloorsAndParticipants(t *testing.T) {
	var inputs recordNodeDynamicInputs
	baseline := &planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-08", EstimateMinutes: dynamicMinutes(600)}
	addDynamicTask(t, &inputs, planningbiz.Schedule{StartDate: "2026-12-01", EstimateMinutes: dynamicMinutes(240)}, "a")
	addDynamicTask(t, &inputs, planningbiz.Schedule{StartDate: "2026-12-06", DueDate: "2026-12-09", EstimateMinutes: dynamicMinutes(90)}, "d")
	ownDates := func(minutes int) *planningbiz.Schedule {
		return &planningbiz.Schedule{StartDate: baseline.StartDate, DueDate: baseline.DueDate, EstimateMinutes: dynamicMinutes(minutes)}
	}
	want := map[string]*planningbiz.Schedule{
		"a": ownDates(240), "b": ownDates(135), "c": ownDates(135),
		"d": {StartDate: "2026-12-06", DueDate: "2026-12-09", EstimateMinutes: dynamicMinutes(90)},
		"":  nil, "other": nil,
	}
	for id, expected := range want {
		summary, own, result, err := inputs.allocate(baseline, []string{"c", "b", "a"}, id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(summary, baseline) || !reflect.DeepEqual(own, expected) {
			t.Fatalf("caller %q summary %+v own %+v, want %+v", id, summary, own, expected)
		}
		if result.BaselineEstimateMinutes == nil || *result.BaselineEstimateMinutes != 600 || result.TaskEstimateMinutes != 330 ||
			result.AllocatedEstimateMinutes != 600 || result.UnallocatedEstimateMinutes != 0 || result.OverAllocatedEstimateMinutes != 0 ||
			result.VisibleTaskCount != 2 || result.ParticipantCount != 1 {
			t.Fatalf("caller %q summary %+v", id, result)
		}
	}
}

func TestRecordNodeDynamicPlanDeterministicRoundingAndOverage(t *testing.T) {
	var inputs recordNodeDynamicInputs
	addDynamicTask(t, &inputs, planningbiz.Schedule{EstimateMinutes: dynamicMinutes(5)}, "d", "a", "d")
	addDynamicTask(t, &inputs, planningbiz.Schedule{EstimateMinutes: dynamicMinutes(8)}, "c")
	addDynamicTask(t, &inputs, planningbiz.Schedule{EstimateMinutes: dynamicMinutes(4)})
	owners := []string{"c", "a", "b", "a"}
	for _, scenario := range []struct {
		baseline, summary, overage int
		own                        map[string]int
	}{
		{23, 23, 0, map[string]int{"a": 5, "b": 4, "c": 8, "d": 2}},
		{16, 17, 1, map[string]int{"a": 3, "b": 0, "c": 8, "d": 2}},
	} {
		for id, expected := range scenario.own {
			summary, own, result, err := inputs.allocate(&planningbiz.Schedule{EstimateMinutes: dynamicMinutes(scenario.baseline)}, owners, id)
			if err != nil {
				t.Fatal(err)
			}
			if own == nil || own.EstimateMinutes == nil || *own.EstimateMinutes != expected || *summary.EstimateMinutes != scenario.summary ||
				result.TaskEstimateMinutes != 17 || result.UnallocatedEstimateMinutes != 4 ||
				result.AllocatedEstimateMinutes != int64(scenario.summary-4) || result.OverAllocatedEstimateMinutes != int64(scenario.overage) {
				t.Fatalf("baseline %d caller %q summary %+v own %+v result %+v", scenario.baseline, id, summary, own, result)
			}
		}
	}
	if !reflect.DeepEqual(owners, []string{"c", "a", "b", "a"}) {
		t.Fatalf("caller owner list was mutated: %v", owners)
	}
}

func TestRecordNodeDynamicPlanMissingEstimatesAndNoOwners(t *testing.T) {
	var inputs recordNodeDynamicInputs
	addDynamicTask(t, &inputs, planningbiz.Schedule{StartDate: "2026-12-08"}, "participant")
	addDynamicTask(t, &inputs, planningbiz.Schedule{DueDate: "2026-12-04"}, "participant")
	summary, own, result, err := inputs.allocate(nil, []string{"owner"}, "participant")
	if err != nil {
		t.Fatal(err)
	}
	expectedOwn := &planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-08"}
	if summary != nil || !reflect.DeepEqual(own, expectedOwn) || result.ParticipantCount != 1 || result.VisibleTaskCount != 2 {
		t.Fatalf("unestimated tasks changed estimate: %+v %+v %+v", summary, own, result)
	}
	addDynamicTask(t, &inputs, planningbiz.Schedule{EstimateMinutes: dynamicMinutes(0)}, "participant")
	summary, own, result, err = inputs.allocate(nil, []string{"owner"}, "participant")
	if err != nil || summary == nil || summary.EstimateMinutes == nil || *summary.EstimateMinutes != 0 ||
		own == nil || own.EstimateMinutes == nil || *own.EstimateMinutes != 0 || result.BaselineEstimateMinutes != nil {
		t.Fatalf("explicit zero must survive: %+v %+v %+v %v", summary, own, result, err)
	}
	_, own, _, err = inputs.allocate(nil, []string{"owner"}, "owner")
	if err != nil || own != nil {
		t.Fatalf("other member's explicit zero must not fill own estimate: %+v %v", own, err)
	}
	addDynamicTask(t, &inputs, planningbiz.Schedule{EstimateMinutes: dynamicMinutes(3)}, "participant")
	addDynamicTask(t, &inputs, planningbiz.Schedule{EstimateMinutes: dynamicMinutes(4)})
	summary, own, result, err = inputs.allocate(&planningbiz.Schedule{EstimateMinutes: dynamicMinutes(11)}, nil, "participant")
	if err != nil || *summary.EstimateMinutes != 11 || *own.EstimateMinutes != 3 || result.AllocatedEstimateMinutes != 3 || result.UnallocatedEstimateMinutes != 8 {
		t.Fatalf("ownerless baseline remainder must be unallocated: %+v %+v %+v %v", summary, own, result, err)
	}
}
