package agent

import (
	"slices"
	"strings"
	"testing"
)

func TestValidPlanSteps(t *testing.T) {
	step := func(id, title, status string) PlanStep { return PlanStep{ID: id, Title: title, Status: status} }
	many := make([]PlanStep, maxPlanSteps+1)
	for i := range many {
		many[i] = step("s"+strings.Repeat("x", i), "步骤", "pending")
	}
	if !ValidPlanSteps(many[:maxPlanSteps]) || !ValidPlanSteps([]PlanStep{step("a", strings.Repeat("步", maxPlanStepTitle), "active")}) {
		t.Fatal("a plan within the limits was refused")
	}
	for name, steps := range map[string][]PlanStep{
		"no step": nil, "too many steps": many,
		"repeated ID":    {step("a", "一", "pending"), step("a", "二", "pending")},
		"no ID":          {step("", "一", "pending")},
		"credential ID":  {step("ones_pat_0123456789", "一", "pending")},
		"unknown status": {step("a", "一", "done")},
		"no title":       {step("a", " ", "pending")},
		"long title":     {step("a", strings.Repeat("步", maxPlanStepTitle+1), "pending")},
		"two lines":      {step("a", "一\n二", "pending")},
	} {
		if ValidPlanSteps(steps) {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestRunPlanProgress(t *testing.T) {
	plan := RunPlan{Steps: []PlanStep{{Status: "completed"}, {Status: "skipped"}, {Status: "failed"}, {Status: "active"}, {Status: "active"}, {Status: "pending"}}}
	plan.Summarize()
	if plan.TotalSteps != 6 || plan.CompletedSteps != 2 || plan.CurrentStep != 4 {
		t.Fatalf("progress = %+v", plan)
	}
}

func TestRunAllowedActions(t *testing.T) {
	owner, admin := RunControl{Owner: true, Editor: true}, RunControl{Admin: true, Editor: true}
	reader := RunControl{Owner: true}
	question := &PendingQuestion{Seq: 4}
	for _, tc := range []struct {
		status   string
		question *PendingQuestion
		control  RunControl
		want     string
	}{
		{"running", nil, owner, "suspend cancel"},
		{"running", nil, RunControl{}, ""},
		{"waiting_input", question, owner, "answer suspend cancel"},
		{"waiting_input", question, admin, "suspend cancel"},
		{"suspended", question, owner, "resume cancel"},
		{"suspended", nil, RunControl{Owner: true, Editor: true, Unstopped: true}, "cancel"},
		{"waiting_input", question, reader, "suspend cancel"},
		{"suspended", nil, reader, "cancel"},
		{"suspended", nil, admin, "resume cancel"},
		{"completed", nil, owner, ""},
	} {
		got := Run{Status: tc.status, PendingQuestion: tc.question}.AllowedActions(tc.control)
		if got == nil || !slices.Equal(got, strings.Fields(tc.want)) {
			t.Errorf("%s for %+v: %q, want %q", tc.status, tc.control, got, tc.want)
		}
	}
}
