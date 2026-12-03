package store

import (
	"errors"
	"testing"
)

func TestParseCrossProjectPlanDependencyInput(t *testing.T) {
	const (
		targetRoot      = "01961409-0ed9-720a-902a-100000000001"
		targetTask      = "01961409-0ed9-720a-902a-100000000002"
		predecessorRoot = "01961409-0ed9-720a-902a-100000000003"
		predecessorTask = "01961409-0ed9-720a-902a-100000000004"
	)
	predecessor := CrossProjectPlanEndpoint{
		ProjectID: "predecessor", RootRecordID: predecessorRoot,
		ActivityID: (planActivityEndpoint{recordID: predecessorRoot, nodeID: "review"}).id(),
	}
	valid := UpdateCrossProjectPlanDependencyInput{
		TargetID: recordPlanRowID(targetTask), Predecessor: predecessor, Revision: "1111111111111111111111111111111111111111111111111111111111111111", Kind: taskDependencyFinishToStart,
	}
	for _, test := range []struct {
		name   string
		change func(*UpdateCrossProjectPlanDependencyInput)
		code   string
	}{
		{name: "task may depend on a node for start", change: func(_ *UpdateCrossProjectPlanDependencyInput) {}},
		{name: "node may depend on a task for finish", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.TargetID, input.Kind = (planActivityEndpoint{recordID: targetRoot, nodeID: "release"}).id(), taskDependencyFinishToFinish
			input.Predecessor.ActivityID = recordPlanRowID(predecessorTask)
		}},
		{name: "remove without kind", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.Remove, input.Kind = true, ""
		}},
		{name: "node may depend on a node for start", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.TargetID = (planActivityEndpoint{recordID: targetRoot, nodeID: "release"}).id()
		}},
		{name: "unknown kind", code: "invalid_cross_project_plan_dependency", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.Kind = "unsupported"
		}},
		{name: "missing predecessor root", code: "invalid_cross_project_plan_dependency", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.Predecessor.RootRecordID = ""
		}},
		{name: "non-v7 activity ID", code: "invalid_cross_project_plan_dependency", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.TargetID = recordPlanRowID("01961409-0ed9-420a-902a-100000000002")
		}},
		{name: "noncanonical activity ID case", code: "invalid_cross_project_plan_dependency", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.TargetID = recordPlanRowID("01961409-0ED9-720A-902A-100000000002")
		}},
		{name: "non-RFC UUID variant in node activity", code: "invalid_cross_project_plan_dependency", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.Predecessor.ActivityID = "node:01961409-0ed9-720a-702a-100000000003:review"
		}},
		{name: "same project", code: "invalid_cross_project_plan_dependency", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.Predecessor.ProjectID = "target"
		}},
		{name: "kind and remove are exclusive", code: "invalid_cross_project_plan_dependency", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.Remove = true
		}},
		{name: "missing revision", code: "invalid_revision", change: func(input *UpdateCrossProjectPlanDependencyInput) {
			input.Revision = ""
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := valid
			test.change(&input)
			target, predecessor, err := parseCrossProjectPlanDependencyInput("target", targetRoot, input)
			if test.code == "" {
				if err != nil || target.id() != input.TargetID || predecessor.id() != input.Predecessor.ActivityID {
					t.Fatalf("unexpected endpoint parse: target=%+v predecessor=%+v err=%v", target, predecessor, err)
				}
				return
			}
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != test.code {
				t.Fatalf("expected error %q, got %v", test.code, err)
			}
		})
	}
}
