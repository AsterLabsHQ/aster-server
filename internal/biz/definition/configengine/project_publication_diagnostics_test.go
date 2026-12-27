package configengine

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestProjectPublicationDiagnosticsKeepFirstErrorAndLocateIndependentIssues(t *testing.T) {
	config := ProjectDefinition{
		Types:  []ProjectWorkItemType{{ID: "asset", Name: "资产", FieldBindings: []ProjectFieldBinding{{FieldID: "missing-field"}}}},
		Fields: []ProjectField{{ID: "effort", Name: "制作工时", Kind: "number"}},
		Forms:  []ProjectForm{{ID: "asset-form", Name: "资产表单", TypeID: "asset", Fields: []ProjectFormField{{FieldID: "effort"}}}},
		Workflows: []ProjectWorkflow{{
			ID: "review", Name: "资产评审", InitialStatusID: "todo",
			Statuses: []WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"},
				{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "已完成", Category: "done"}},
			NodeFlow: &ProjectNodeFlow{StartNodeID: "first", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []ProjectWorkflowNode{{ID: "first", Name: "初审"}, {ID: "second", Name: "复审", RoleIDs: []string{"missing-role"}}},
				Edges: []ProjectNodeEdge{{From: "first", To: "second", Condition: &ProjectNodeCondition{FieldID: "absent", Equals: json.RawMessage(`true`)}}},
			},
		}},
		Relations: []Relation{{ID: "contains", Name: "使用资产", SourceTypeID: "shot", TargetTypeID: "asset"}},
		Rollups: []ProjectRollup{{ID: "total", Name: "工时合计", SourceTypeID: "asset", Operation: "count",
			Path: []ProjectRollupHop{{RelationID: "bad-relation", Direction: "forward"}}}},
	}
	if err := normalizeProjectNodeFlowDraft(config.Workflows[0].NodeFlow); err != nil {
		t.Fatal(err)
	}
	type finding struct {
		code     string
		location TemplatePublicationLocation
	}
	var findings []finding
	var first error
	visitProjectPublicationIssues(config, func(err error, location TemplatePublicationLocation) bool {
		var problem *Error
		if !errors.As(err, &problem) {
			t.Fatalf("unexpected diagnostic error: %v", err)
		}
		if first == nil {
			first = err
		}
		findings = append(findings, finding{problem.Code, location})
		return false
	})
	want := []finding{
		{"invalid_project_field_binding", TemplatePublicationLocation{Section: "types", ID: "asset", Name: "资产", ItemID: "missing-field"}},
		{"invalid_project_form_field", TemplatePublicationLocation{Section: "forms", ID: "asset-form", Name: "资产表单", ItemID: "effort", ItemName: "制作工时"}},
		{"invalid_project_node_role", TemplatePublicationLocation{Section: "workflows", ID: "review", Name: "资产评审", ItemID: "first", ItemName: "初审"}},
		{"invalid_project_node_role", TemplatePublicationLocation{Section: "workflows", ID: "review", Name: "资产评审", ItemID: "second", ItemName: "复审"}},
		{"invalid_project_node_condition", TemplatePublicationLocation{Section: "workflows", ID: "review", Name: "资产评审", ItemID: "first/second", ItemName: "初审 → 复审"}},
		{"invalid_project_relation_type", TemplatePublicationLocation{Section: "relations", ID: "contains", Name: "使用资产"}},
		{"invalid_project_rollup_path", TemplatePublicationLocation{Section: "rollups", ID: "total", Name: "工时合计"}},
	}
	if !reflect.DeepEqual(findings, want) {
		t.Fatalf("findings = %+v, want %+v", findings, want)
	}
	if canonical := validateProjectPublication(config); !reflect.DeepEqual(canonical, first) {
		t.Fatalf("canonical publication error = %+v, first diagnostic = %+v", canonical, first)
	}
}
