package planning

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/platform/errs"
)

func TestCrossProjectPlanScheduleKeepsLegacyFingerprintInput(t *testing.T) {
	for _, test := range []struct {
		input CrossProjectPlanScheduleInput
		want  string
	}{
		{want: `{"plans":null,"anchorDate":"","direction":""}`},
		{
			input: CrossProjectPlanScheduleInput{
				Plans:      []CrossProjectPlanReference{{ProjectID: "first", RecordID: "one"}, {ProjectID: "second", RecordID: "two"}},
				AnchorDate: "2026-12-04", Direction: "forward",
			},
			want: `{"plans":[{"projectId":"first","recordId":"one"},{"projectId":"second","recordId":"two"}],"anchorDate":"2026-12-04","direction":"forward"}`,
		},
	} {
		encoded, err := json.Marshal(test.input)
		if err != nil || string(encoded) != test.want {
			t.Fatalf("changed fingerprint input: got %s (%v), want %s", encoded, err, test.want)
		}
	}
}

func TestNormalizeCrossProjectPlanScheduleInput(t *testing.T) {
	const otherRecordID = "01961409-0ed9-720a-902a-100000000003"
	first := CrossProjectPlanReference{ProjectID: "first", RecordID: "01961409-0ed9-720a-902a-100000000001"}
	second := CrossProjectPlanReference{ProjectID: "first", RecordID: "01961409-0ed9-720a-902a-100000000002"}
	third := CrossProjectPlanReference{ProjectID: "second", RecordID: first.RecordID}
	one := CrossProjectPlanEndpoint{ProjectID: first.ProjectID, RootRecordID: first.RecordID, ActivityID: planningcontract.RecordPlanRowID(first.RecordID)}
	two := CrossProjectPlanEndpoint{ProjectID: second.ProjectID, RootRecordID: second.RecordID,
		ActivityID: (planningcontract.PlanActivityEndpoint{RecordID: second.RecordID, NodeID: "review"}).ID()}
	three := CrossProjectPlanEndpoint{ProjectID: third.ProjectID, RootRecordID: third.RecordID, ActivityID: planningcontract.RecordPlanRowID(third.RecordID)}
	input := CrossProjectPlanScheduleInput{
		Plans: []CrossProjectPlanReference{third, second, first}, AnchorDate: "2026-12-04", Direction: "forward",
		Durations: []CrossProjectPlanScheduleDuration{
			{CrossProjectPlanEndpoint: three, Workdays: 2}, {CrossProjectPlanEndpoint: one, Workdays: 3},
		},
		Fixed: []CrossProjectPlanEndpoint{two},
	}
	normalized, projects, err := normalizeCrossProjectPlanScheduleInput(input)
	if err != nil || !slices.Equal(projects, []string{"first", "second"}) ||
		!slices.Equal(normalized.Plans, []CrossProjectPlanReference{first, second, third}) ||
		!slices.Equal(normalized.Durations, []CrossProjectPlanScheduleDuration{
			{CrossProjectPlanEndpoint: one, Workdays: 3}, {CrossProjectPlanEndpoint: three, Workdays: 2},
		}) || !slices.Equal(normalized.Fixed, []CrossProjectPlanEndpoint{two}) {
		t.Fatalf("expected canonical plan and options order, got %+v, %+v, %v", normalized, projects, err)
	}
	normalized.Fixed[0] = one
	if !slices.Equal(input.Plans, []CrossProjectPlanReference{third, second, first}) ||
		input.Durations[0].CrossProjectPlanEndpoint != three || input.Fixed[0] != two {
		t.Fatalf("normalization mutated caller data: %+v", input)
	}

	for _, tt := range []struct {
		name string
		edit func(*CrossProjectPlanScheduleInput)
	}{
		{name: "one project", edit: func(input *CrossProjectPlanScheduleInput) { input.Plans = []CrossProjectPlanReference{first, second} }},
		{name: "repeated plan", edit: func(input *CrossProjectPlanScheduleInput) {
			input.Plans = []CrossProjectPlanReference{first, third, first}
		}},
		{name: "invalid calendar date", edit: func(input *CrossProjectPlanScheduleInput) { input.AnchorDate = "2026-02-30" }},
		{name: "unselected root", edit: func(input *CrossProjectPlanScheduleInput) {
			input.Fixed = []CrossProjectPlanEndpoint{{ProjectID: "first", RootRecordID: otherRecordID, ActivityID: one.ActivityID}}
		}},
		{name: "non-v7 activity ID", edit: func(input *CrossProjectPlanScheduleInput) {
			invalidTarget := two
			invalidTarget.ActivityID = planningcontract.RecordPlanRowID("01961409-0ed9-420a-902a-100000000003")
			input.Fixed = []CrossProjectPlanEndpoint{invalidTarget}
		}},
		{name: "duration and fixed", edit: func(input *CrossProjectPlanScheduleInput) { input.Fixed = []CrossProjectPlanEndpoint{one} }},
		{name: "invalid duration", edit: func(input *CrossProjectPlanScheduleInput) {
			input.Durations = []CrossProjectPlanScheduleDuration{{CrossProjectPlanEndpoint: one, Workdays: 367}}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			request := input
			tt.edit(&request)
			_, _, err := normalizeCrossProjectPlanScheduleInput(request)
			var domain *errs.Error
			if !errors.As(err, &domain) || domain.Code != "invalid_cross_project_plan_schedule" {
				t.Fatalf("invalid inputs were not rejected: %v", err)
			}
		})
	}
}
