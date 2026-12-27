package configengine

import (
	"errors"
	"slices"
	"testing"
)

func TestProjectNodeReviewIssuesConfiguration(t *testing.T) {
	issues := &ProjectNodeReviewIssues{TypeID: "issue", RelationID: "tracks"}
	if err := normalizeProjectNodeReviewIssues(issues); err != nil || issues.BlockCompletion != ReviewIssuesBlockNone {
		t.Fatalf("expected optional gate, got %+v (%v)", issues, err)
	}
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{
			{ID: "request", RoleIDs: []string{"reviewer"}, WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow"},
			{ID: "issue"}, {ID: "unrelated"},
		},
		Roles:     []ProjectRoleDefinition{{ID: "reviewer"}},
		Relations: []Relation{{ID: "tracks", SourceTypeID: "issue", TargetTypeID: "request"}},
		Workflows: []ProjectWorkflow{{ID: "flow", InitialStatusID: "todo", Statuses: defaultWorkflow().Statuses,
			NodeFlow: &ProjectNodeFlow{StartNodeID: "review", InProgressStatusID: "in_progress", CompletedStatusID: "done",
				Nodes: []ProjectWorkflowNode{{ID: "review", Name: "Review", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"reviewer"}, Issues: issues}},
			}}},
	}
	if err := validateProjectPublication(config); err != nil {
		t.Fatalf("relationship with the issue at its source end was rejected: %v", err)
	}
	config.Relations[0].TargetTypeID = "unrelated"
	var problem *Error
	if err := validateProjectPublication(config); !errors.As(err, &problem) || problem.Code != "invalid_project_review_issue_relation" {
		t.Fatalf("an unrelated endpoint was accepted: %v", err)
	}
	config.Relations[0].TargetTypeID = "request"
	config.Types[1].IsTask = true
	if err := validateProjectPublication(config); !errors.As(err, &problem) || problem.Code != "invalid_project_review_issue_type" {
		t.Fatalf("a task target was accepted without an owner: %v", err)
	}
}

func TestProjectNodeReviewIssueImportDependencies(t *testing.T) {
	issues := &ProjectNodeReviewIssues{TypeID: "issue", RelationID: "tracks", BlockCompletion: ReviewIssuesBlockOpen}
	config := ProjectDefinition{Workflows: []ProjectWorkflow{{ID: "flow", NodeFlow: &ProjectNodeFlow{
		Nodes: []ProjectWorkflowNode{{ID: "review", Issues: issues}},
	}}}}
	component := projectImportComponents(config)[0]
	want := []ProjectTemplateImportReference{{Kind: projectDefinitionType, ID: "issue"}, {Kind: projectDefinitionRelation, ID: "tracks"}}
	if !slices.Equal(component.Dependencies, want) {
		t.Fatalf("review issue dependencies: %+v", component.Dependencies)
	}
	rewritten := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{
		want[0]: "local-issue", want[1]: "local-tracks",
	}, "flow", "Flow")
	mapped := rewritten.Definition.(ProjectWorkflow).NodeFlow.Nodes[0].Issues
	if mapped.TypeID != "local-issue" || mapped.RelationID != "local-tracks" || mapped.BlockCompletion != ReviewIssuesBlockOpen ||
		issues.TypeID != "issue" || issues.RelationID != "tracks" {
		t.Fatalf("rewriting the issue binding got %+v and altered source %+v", mapped, issues)
	}
}
