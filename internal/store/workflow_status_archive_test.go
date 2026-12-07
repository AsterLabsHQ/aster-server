package store

import (
	"encoding/json"
	"errors"
	"testing"
)

func testStatusArchiveWorkflow() *Workflow {
	return &Workflow{
		InitialStatusID: "open",
		Statuses: []WorkflowStatus{
			{ID: "open", Name: "待处理", Category: "todo"},
			{ID: "active", Name: "处理中", Category: "in_progress"},
			{ID: "closed", Name: "已关闭", Category: "done", ArchiveOnEnter: true},
		},
		Transitions: []WorkflowTransition{
			{From: "open", To: "active"}, {From: "active", To: "closed"}, {From: "closed", To: "open"},
		},
	}
}

func TestWorkflowStatusArchiveValidationAndPersistence(t *testing.T) {
	workflow := testStatusArchiveWorkflow()
	if err := normalizeWorkflow(workflow); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(workflow)
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := decodeWorkflow(raw)
	if err != nil || !statusArchivesOnEnter(persisted, "closed") || statusArchivesOnEnter(persisted, "open") {
		t.Fatalf("archive status did not survive round trip: %+v, %v", persisted, err)
	}
	historical, err := decodeWorkflow([]byte(`{"initialStatusId":"open","statuses":[{"id":"open","name":"待处理","category":"todo"},{"id":"closed","name":"已关闭","category":"done"}]}`))
	if err != nil || statusArchivesOnEnter(historical, "closed") {
		t.Fatalf("historical status was changed: %+v, %v", historical, err)
	}

	for _, tc := range []struct {
		name         string
		initialID    string
		statusIndex  int
		withNodeFlow bool
	}{
		{name: "initial done", initialID: "closed", statusIndex: 2},
		{name: "non-done", initialID: "open", statusIndex: 1},
		{name: "node flow", initialID: "open", statusIndex: 2, withNodeFlow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workflow := testStatusArchiveWorkflow()
			workflow.InitialStatusID = tc.initialID
			workflow.Statuses[tc.statusIndex].ArchiveOnEnter = true
			spaceFlow := ProjectWorkflow{InitialStatusID: workflow.InitialStatusID, Statuses: workflow.Statuses}
			for _, edge := range workflow.Transitions {
				spaceFlow.Transitions = append(spaceFlow.Transitions, ProjectWorkflowTransition{From: edge.From, To: edge.To})
			}
			if tc.withNodeFlow {
				spaceFlow.NodeFlow = &ProjectNodeFlow{}
			}
			wantStatusID := workflow.Statuses[tc.statusIndex].ID
			location, err := validateProjectWorkflowGraph(spaceFlow, TemplatePublicationLocation{Section: "workflows", ID: "primary"})
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "invalid_workflow_status_archive" || location.ItemID != wantStatusID {
				t.Fatalf("invalid archive setting located at %+v, error %v", location, err)
			}
			if !tc.withNodeFlow {
				if err := normalizeWorkflow(workflow); !errors.As(err, &domain) || domain.Code != "invalid_workflow_status_archive" {
					t.Fatalf("legacy workflow accepted invalid archive setting: %v", err)
				}
			}
		})
	}
}

func TestTemplateSimulationStopsAfterStatusArchives(t *testing.T) {
	workflow := testStatusArchiveWorkflow()
	transitions := make([]ProjectWorkflowTransition, 0, len(workflow.Transitions))
	for _, transition := range workflow.Transitions {
		transitions = append(transitions, ProjectWorkflowTransition{From: transition.From, To: transition.To})
	}
	contents := templateContentsFromDefinition(t, ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "事项", FieldBindings: []ProjectFieldBinding{}, RoleIDs: []string{},
			WorkflowIDs: []string{"archive"}, DefaultWorkflowID: "archive"}},
		Workflows: []ProjectWorkflow{{ID: "archive", Key: "archive", Name: "归档流程", InitialStatusID: workflow.InitialStatusID,
			Statuses: workflow.Statuses, Transitions: transitions}},
	}, nil)
	input := TemplateSimulationInput{DraftRevision: 1, TypeID: "issue"}
	for _, target := range []string{"active", "closed", "open", "active"} {
		input.Steps = append(input.Steps, TemplateSimulationStep{ActorID: "sample", Action: "transition", TargetStatusID: target})
	}
	result, err := replayDefinitionSimulation(t.Context(), nil, "tenant", "", contents, input, definitionSimulationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Archived || result.Status != "closed" || len(result.Steps) != 3 || !result.Steps[0].Accepted || result.Steps[0].Archived ||
		!result.Steps[1].Accepted || !result.Steps[1].Archived || result.Steps[2].Accepted || !result.Steps[2].Archived ||
		result.Steps[2].Issue == nil || result.Steps[2].Issue.Code != "record_archived" {
		t.Fatalf("archive was not replayed as a terminal sample effect: %+v", result)
	}
}
