package panorama

import (
	"reflect"
	"testing"
)

func TestPanoramaTeamNodeOwnerPlansMatchIndividualAllocation(t *testing.T) {
	owners := []string{"a", "b", "c"}
	minutes := func(value int) *int { return &value }
	var inputs recordNodeDynamicInputs
	addTask := func(schedule itemSchedule, assignees ...string) {
		t.Helper()
		if err := inputs.addTaskForAssignees(schedule, assignees); err != nil {
			t.Fatal(err)
		}
	}
	addTask(itemSchedule{EstimateMinutes: minutes(5)}, "a", "participant")
	addTask(itemSchedule{EstimateMinutes: minutes(8)}, "c")
	addTask(itemSchedule{EstimateMinutes: minutes(4)})
	for _, baseline := range []*itemSchedule{
		{EstimateMinutes: minutes(23)},
		{StartDate: "2026-12-01", DueDate: "2026-12-03"},
		nil,
	} {
		team := make(panoramaTeamNodeWorkloads)
		if err := applyPanoramaTeamNodeOwnerPlans(team, inputs, baseline, owners, nil, len(owners)); err != nil {
			t.Fatal(err)
		}
		for _, owner := range owners {
			_, want, _, err := inputs.allocate(baseline, owners, owner)
			if err != nil {
				t.Fatal(err)
			}
			var got *itemSchedule
			if subject := team[owner]; subject != nil {
				got = subject.plan
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("baseline %+v, owner %q: got %+v, want %+v", baseline, owner, got, want)
			}
		}
		if team["participant"] != nil {
			t.Fatal("owner allocation assigned node pool minutes to a task-only participant")
		}
		selected := make(panoramaTeamNodeWorkloads)
		if err := applyPanoramaTeamNodeOwnerPlans(selected, inputs, baseline, owners, panoramaWorkloadMembers{"c": true}, 1); err != nil {
			t.Fatal(err)
		}
		if len(selected) != 1 || selected["c"] == nil || !reflect.DeepEqual(selected["c"].plan, team["c"].plan) {
			t.Fatalf("filtered owner allocation changed the member's full-pool share: %+v", selected)
		}
	}
}
