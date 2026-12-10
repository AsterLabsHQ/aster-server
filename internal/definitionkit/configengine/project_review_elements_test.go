package configengine

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestProjectReviewElementExpansionPreservesAuthorship(t *testing.T) {
	var plan ProjectPlanDeliverables
	input := `{"generate":[{"id":"chosen","elementKey":"review","overrides":{"conditions":[],"requireCompletion":false}},` +
		`{"id":"direct","targetTypeId":"deliverable","title":"Direct"}]}`
	if err := json.Unmarshal([]byte(input), &plan); err != nil {
		t.Fatal(err)
	}
	config := ProjectDefinition{
		ReviewElements: []ProjectReviewElementDefinition{{
			Key: "review", TargetTypeID: "deliverable", Title: "  Evidence  ", RequireCompletion: true, Trimmable: true,
			Conditions: []ProjectNodeCondition{{FieldID: "eligible", Equals: json.RawMessage("true")}},
		}},
		NodeResources: []ProjectNodeResource{{ID: "stage", PlanDeliverables: &ProjectPlanDeliverables{
			Generate: []ProjectPlanDeliverableGeneration{{ID: "resource-direct", TargetTypeID: "deliverable", Title: "Resource"}},
		}}},
		Workflows: []ProjectWorkflow{{ID: "flow", NodeFlow: &ProjectNodeFlow{
			Nodes: []ProjectWorkflowNode{{ID: "stage", ResourceID: "stage", PlanDeliverables: &plan}},
		}}},
	}
	if err := normalizeProjectReviewElements(config.ReviewElements); err != nil {
		t.Fatal(err)
	}
	if err := normalizeProjectPlanDeliverables(&config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables); err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	expanded, err := expandProjectReviewElements(config)
	if err != nil {
		t.Fatal(err)
	}
	entries := expanded.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate
	if len(entries) != 3 || entries[0].ID != "resource-direct" || entries[2].ID != "direct" {
		t.Fatalf("expected resource generation followed by node generation, got %+v", entries)
	}
	want := ProjectPlanDeliverableGeneration{ID: "chosen", ElementKey: "review", TargetTypeID: "deliverable", Title: "Evidence", Trimmable: true}
	if !reflect.DeepEqual(entries[1], want) {
		t.Fatalf("override did not replace both authored defaults: %+v", entries[1])
	}
	after, err := json.Marshal(config)
	if err != nil || !slices.Equal(before, after) {
		t.Fatalf("expansion changed the authored configuration: %s / %s (%v)", before, after, err)
	}
	if raw, err := json.Marshal(plan); err != nil || string(raw) != input {
		t.Fatalf("expected authored JSON to retain an explicit false and empty list, got %s (%v)", raw, err)
	}
}

func TestProjectReviewElementMissingLocations(t *testing.T) {
	plan := &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{{ID: "evidence", ElementKey: "deleted"}}}
	config := ProjectDefinition{
		NodeResources: []ProjectNodeResource{{ID: "review-resource", PlanDeliverables: plan}},
		Workflows: []ProjectWorkflow{{ID: "review-flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{
			{ID: "linked", ResourceID: "review-resource"},
			{ID: "own", PlanDeliverables: plan},
		}}}},
	}
	var issue *Error
	var locations []TemplatePublicationLocation
	visitProjectPublicationIssues(config, func(err error, location TemplatePublicationLocation) bool {
		if !errors.As(err, &issue) || issue.Code != "review_element_referenced" {
			t.Fatalf("unexpected issue %v", err)
		}
		locations = append(locations, location)
		return false
	})
	expected := []TemplatePublicationLocation{
		{Section: "nodeResources", ID: "review-resource"},
		{Section: "workflows", ID: "review-flow", ItemID: "linked"},
		{Section: "workflows", ID: "review-flow", ItemID: "own"},
	}
	if !slices.Equal(locations, expected) {
		t.Fatalf("missing locations: got %+v, want %+v", locations, expected)
	}
	if err := validateProjectPublication(config); !errors.As(err, &issue) || issue.Code != "review_element_referenced" ||
		!strings.Contains(issue.Message, "review-flow/linked") || !strings.Contains(issue.Message, "review-flow/own") {
		t.Fatalf("publication did not identify all impacted nodes: %v", err)
	}
}

func TestProjectReviewElementExpandedValidation(t *testing.T) {
	condition := ProjectNodeCondition{FieldID: "private", Equals: json.RawMessage("true")}
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{
			{ID: "source", DefaultWorkflowID: "flow", WorkflowIDs: []string{"flow"}, RoleIDs: []string{"reader"},
				FieldBindings: []ProjectFieldBinding{{FieldID: "private", ReadRoleIDs: []string{"reader"}}}},
			{ID: "deliverable"},
		},
		Fields: []ProjectField{{ID: "private", Kind: "boolean"}},
		Roles:  []ProjectRoleDefinition{{ID: "reader"}},
		ReviewElements: []ProjectReviewElementDefinition{{
			Key: "review", TargetTypeID: "deliverable", Title: "Evidence", Conditions: []ProjectNodeCondition{condition},
		}},
		NodeResources: []ProjectNodeResource{{ID: "shared", RoleIDs: []string{"reader"}, PlanDeliverables: &ProjectPlanDeliverables{
			Generate: []ProjectPlanDeliverableGeneration{{ID: "required", ElementKey: "review"}},
		}}},
		Workflows: []ProjectWorkflow{{ID: "flow", NodeFlow: &ProjectNodeFlow{
			Nodes: []ProjectWorkflowNode{{ID: "stage", ResourceID: "shared"}},
		}}},
	}
	var issue *Error
	if err := validateProjectPublication(config); !errors.As(err, &issue) || issue.Code != "restricted_plan_deliverable_condition_field" {
		t.Fatalf("a resource generation could read a restricted field: %v", err)
	}
	node := &config.Workflows[0].NodeFlow.Nodes[0]
	node.PlanDeliverables = &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{{ID: "another", ElementKey: "review"}}}
	if err := validateProjectPublication(config); !errors.As(err, &issue) || issue.Code != "duplicate_review_element_reference" {
		t.Fatalf("the same element can be generated twice in one node: %v", err)
	}
}

func TestProjectReviewElementCompletionOverrideValidation(t *testing.T) {
	optional := false
	entry := ProjectPlanDeliverableGeneration{ID: "required", ElementKey: "review", Overrides: &ProjectReviewElementOverrides{RequireCompletion: &optional}}
	plan := &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{entry}}
	elements := map[string]ProjectReviewElementDefinition{"review": {
		Key: "review", TargetTypeID: "deliverable", Title: "Evidence", WorkflowID: "flow", ConclusionNodeID: "review",
		RequireCompletion: true, RequireConclusion: PlanDeliverableConclusionPassed,
	}}
	var issue *Error
	if _, err := expandProjectReviewElementPlan(plan, nil, elements); !errors.As(err, &issue) || issue.Code != "invalid_project_plan_deliverable_conclusion" {
		t.Fatalf("an optional override must still pass the existing conclusion gate validator: %v", err)
	}
}
