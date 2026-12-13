package configengine

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

func TestWorkflowSelectionOrderAndFallback(t *testing.T) {
	definition := workflowSelectionTestConfig()
	kind := definition.Types[0]
	for _, tc := range []struct {
		name     string
		explicit string
		values   map[string]json.RawMessage
		want     string
	}{
		{"explicit choice", "manual", map[string]json.RawMessage{"classification": json.RawMessage(`"urgent"`), "requires-review": json.RawMessage(`true`)}, "manual"},
		{"all conditions match and take priority", "", map[string]json.RawMessage{"classification": json.RawMessage(`"urgent"`), "requires-review": json.RawMessage(`true`)}, "review"},
		{"only the later group matches", "", map[string]json.RawMessage{"classification": json.RawMessage(`"urgent"`), "requires-review": json.RawMessage(`false`)}, "fast"},
		{"missing conditions", "", map[string]json.RawMessage{"classification": json.RawMessage(`null`)}, "ordinary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SelectRecordCreationWorkflowForBusinessLine(kind, tc.explicit, tc.values, ""); got != tc.want {
				t.Fatalf("selected %q, expected %q", got, tc.want)
			}
		})
	}
}

func TestWorkflowSelectionMatchesThePortableBusinessLineAndFieldConditions(t *testing.T) {
	config := workflowSelectionTestConfig()
	kind := &config.Types[0]
	kind.WorkflowSelectionRules[0].BusinessLineKey = "customer-delivery"
	kind.WorkflowSelectionRules = append(kind.WorkflowSelectionRules[:1], WorkflowSelectionRule{
		ID: "delivery-fallback", WorkflowID: "fast", BusinessLineKey: "customer-delivery",
	})
	if err := NormalizeProjectDefinition(&config); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProjectPublication(config); err != nil {
		t.Fatal(err)
	}
	normalized, err := json.Marshal(kind.WorkflowSelectionRules[1].Conditions)
	if err != nil || string(normalized) != "[]" {
		t.Fatalf("a key-only rule must represent its field conditions as an empty array: %s / %v", normalized, err)
	}
	urgent := map[string]json.RawMessage{
		"classification": json.RawMessage(`"urgent"`), "requires-review": json.RawMessage(`true`),
	}
	for _, tc := range []struct {
		name, explicit, businessLineKey string
		values                          map[string]json.RawMessage
		want                            string
	}{
		{name: "mixed rule wins", businessLineKey: "customer-delivery", values: urgent, want: "review"},
		{name: "key-only fallback", businessLineKey: "customer-delivery", want: "fast"},
		{name: "field values alone are insufficient", values: urgent, want: "ordinary"},
		{name: "different line", businessLineKey: "internal", values: urgent, want: "ordinary"},
		{name: "manual choice wins", explicit: "ordinary", businessLineKey: "customer-delivery", values: urgent, want: "ordinary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SelectRecordCreationWorkflowForBusinessLine(*kind, tc.explicit, tc.values, tc.businessLineKey); got != tc.want {
				t.Fatalf("selected %q, expected %q", got, tc.want)
			}
		})
	}
}

func TestWorkflowSelectionValidationAndPublicationLocations(t *testing.T) {
	config := workflowSelectionTestConfig()
	config.Types[0].WorkflowSelectionRules[0].Conditions[0].Equals = json.RawMessage(` "\u0075rgent" `)
	if err := NormalizeProjectDefinition(&config); err != nil {
		t.Fatal(err)
	}
	if got := string(config.Types[0].WorkflowSelectionRules[0].Conditions[0].Equals); got != `"urgent"` {
		t.Fatalf("condition was not normalized: %s", got)
	}
	if err := ValidateProjectPublication(config); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*ProjectWorkItemType)
		code   string
	}{
		{"duplicate identifier", func(kind *ProjectWorkItemType) { kind.WorkflowSelectionRules[1].ID = kind.WorkflowSelectionRules[0].ID }, "invalid_workflow_selection_rule"},
		{"invalid portable business line", func(kind *ProjectWorkItemType) { kind.WorkflowSelectionRules[0].BusinessLineKey = "invalid key" }, "invalid_workflow_selection_rule"},
		{"missing business line and field conditions", func(kind *ProjectWorkItemType) { kind.WorkflowSelectionRules[0].Conditions = nil }, "invalid_workflow_selection_rule"},
		{"repeated field", func(kind *ProjectWorkItemType) {
			kind.WorkflowSelectionRules[0].Conditions[1] = kind.WorkflowSelectionRules[0].Conditions[0]
		}, "invalid_workflow_selection_condition"},
		{"wrong scalar", func(kind *ProjectWorkItemType) {
			kind.WorkflowSelectionRules[0].Conditions[0].Equals = json.RawMessage(`100`)
		}, "invalid_workflow_selection_condition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := workflowSelectionTestConfig()
			tc.mutate(&config.Types[0])
			requireWorkflowSelectionRequestProblem(t, NormalizeProjectDefinition(&config), tc.code)
		})
	}

	for _, tc := range []struct {
		name   string
		mutate func(*ProjectWorkItemType)
		code   string
	}{
		{"missing workflow", func(kind *ProjectWorkItemType) { kind.WorkflowSelectionRules[0].WorkflowID = "missing" }, "invalid_workflow_selection_rule"},
		{"unbound workflow", func(kind *ProjectWorkItemType) { kind.WorkflowIDs = []string{"ordinary", "fast"} }, "invalid_workflow_selection_rule"},
		{"restricted field", func(kind *ProjectWorkItemType) { kind.FieldBindings[0].ReadGroupIDs = []string{"group"} }, "invalid_workflow_selection_condition"},
		{"unknown crossspacetx.CandidateFieldOption", func(kind *ProjectWorkItemType) {
			kind.WorkflowSelectionRules[0].Conditions[0].Equals = json.RawMessage(`"unknown"`)
		}, "invalid_workflow_selection_condition"},
		{"unbound field", func(kind *ProjectWorkItemType) { kind.FieldBindings = kind.FieldBindings[:1] }, "invalid_workflow_selection_condition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := workflowSelectionTestConfig()
			tc.mutate(&config.Types[0])
			if err := NormalizeProjectDefinition(&config); err != nil {
				t.Fatalf("validly structured draft cannot be repaired: %v", err)
			}
			var issue error
			var location TemplatePublicationLocation
			VisitProjectPublicationIssues(config, func(err error, current TemplatePublicationLocation) bool {
				issue, location = err, current
				return true
			})
			requireWorkflowSelectionRequestProblem(t, issue, tc.code)
			if location.Section != "types" || location.ID != "request" || location.ItemID != "review-rule" {
				t.Fatalf("issue did not point to the affected rule: %+v", location)
			}
		})
	}
}

func requireWorkflowSelectionRequestProblem(t *testing.T, err error, code string) {
	t.Helper()
	var issue *Error
	if !errors.As(err, &issue) || issue.Status != http.StatusBadRequest || issue.Code != code {
		t.Fatalf("expected invalid workflow selection with code %s, got %+v", code, err)
	}
}

func TestWorkflowSelectionImportRewritesAndIsolatesRules(t *testing.T) {
	config := workflowSelectionTestConfig()
	config.Types[0].WorkflowSelectionRules[0].BusinessLineKey = "customer-delivery"
	component := ProjectImportComponents(config)[0]
	field := ProjectTemplateImportReference{Kind: ProjectDefinitionField, ID: "classification"}
	workflow := ProjectTemplateImportReference{Kind: ProjectDefinitionWorkflow, ID: "review"}
	if !slices.Contains(component.Dependencies, field) || !slices.Contains(component.Dependencies, workflow) {
		t.Fatalf("missing workflow selection dependencies: %+v", component.Dependencies)
	}
	rewritten := RewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{
		field: "copied-classification", workflow: "copied-review",
	}, component.Key, component.Name).Definition.(ProjectWorkItemType)
	first := rewritten.WorkflowSelectionRules[0]
	if first.ID != "review-rule" || first.WorkflowID != "copied-review" || first.BusinessLineKey != "customer-delivery" || first.Conditions[0].FieldID != "copied-classification" ||
		string(first.Conditions[0].Equals) != `"urgent"` || rewritten.WorkflowSelectionRules[1].ID != "fast-rule" {
		t.Fatalf("unexpected workflow selection import: %+v", rewritten.WorkflowSelectionRules)
	}
	first.Conditions[0].Equals[1] = 'X'
	if got := string(config.Types[0].WorkflowSelectionRules[0].Conditions[0].Equals); got != `"urgent"` {
		t.Fatalf("source selector was mutated by import: %v", got)
	}
}

func TestWorkflowSelectionForGeneratedTaskIgnoresUnreachableBusinessLine(t *testing.T) {
	kind := workflowSelectionTestConfig().Types[0]
	kind.WorkflowSelectionRules[0].BusinessLineKey = "incident"
	kind.CrossSpaceFields = []ProjectCrossSpaceFieldDefinition{{
		ID: "review-source", Contexts: []string{"create"}, RequiredOnCreate: true, WorkflowIDs: []string{"review"},
	}}
	entry := TaskTemplateItem{InputFieldIDs: []string{"classification"}}
	if TaskTemplateRequiresCrossSpaceField(kind, entry, nil) {
		t.Fatal("a generated task with no business line cannot reach the restricted workflow automatically")
	}
	kind.BusinessLineForm = &ProjectBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "incident"}
	if !TaskTemplateRequiresCrossSpaceField(kind, entry, nil) {
		t.Fatal("the available default line can route a generated task to the restricted workflow")
	}
	config := workflowSelectionTestConfig()
	config.Types[0] = kind
	values := map[string]json.RawMessage{"classification": json.RawMessage(`"urgent"`), "requires-review": json.RawMessage(`true`)}
	if err := ValidateAutomationCreation(&config, Type{ID: kind.ID}, values); err == nil {
		t.Fatal("automation accepted a default workflow that needs a cross-space form submission")
	}
	kind.BusinessLineForm = nil
	entry.WorkflowID = "review"
	if !TaskTemplateRequiresCrossSpaceField(kind, entry, nil) {
		t.Fatal("the same cross-space field remains required when the workflow is selected explicitly")
	}
}

func workflowSelectionTestConfig() ProjectDefinition {
	workflow := func(id string) ProjectWorkflow {
		return ProjectWorkflow{ID: id, Key: id, Name: id, InitialStatusID: "start",
			Statuses: []WorkflowStatus{{ID: "start", Name: "待开始", Category: "todo"}}}
	}
	return ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求",
			WorkflowIDs: []string{"ordinary", "review", "fast"}, DefaultWorkflowID: "ordinary",
			FieldBindings: []ProjectFieldBinding{{FieldID: "classification"}, {FieldID: "requires-review"}},
			WorkflowSelectionRules: []WorkflowSelectionRule{
				{ID: "review-rule", WorkflowID: "review", Conditions: []ProjectFormCondition{
					{FieldID: "classification", Equals: json.RawMessage(`"urgent"`)}, {FieldID: "requires-review", Equals: json.RawMessage(`true`)},
				}},
				{ID: "fast-rule", WorkflowID: "fast", Conditions: []ProjectFormCondition{{FieldID: "classification", Equals: json.RawMessage(`"urgent"`)}}},
			},
		}},
		Fields: []ProjectField{
			{ID: "classification", Key: "classification", Name: "分类", Kind: "select", Options: []crossspacemodel.CandidateFieldOption{{ID: "urgent", Label: "紧急"}}},
			{ID: "requires-review", Key: "requires-review", Name: "需要审核", Kind: "boolean"},
		},
		Workflows: []ProjectWorkflow{workflow("ordinary"), workflow("review"), workflow("fast")},
	}
}
