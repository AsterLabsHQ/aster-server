package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestSpacePublicationDiagnosticsKeepFirstErrorAndLocateIndependentIssues(t *testing.T) {
	config := SpaceConfiguration{
		Types:  []SpaceType{{ID: "asset", Name: "资产", FieldBindings: []SpaceFieldBinding{{FieldID: "missing-field"}}}},
		Fields: []SpaceField{{ID: "effort", Name: "制作工时", Kind: "number"}},
		Forms:  []SpaceForm{{ID: "asset-form", Name: "资产表单", TypeID: "asset", Fields: []SpaceFormField{{FieldID: "effort"}}}},
		Workflows: []SpaceWorkflow{{
			ID: "review", Name: "资产评审", InitialStatusID: "todo",
			Statuses: []WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"},
				{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "已完成", Category: "done"}},
			NodeFlow: &SpaceNodeFlow{StartNodeID: "first", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []SpaceWorkflowNode{{ID: "first", Name: "初审"}, {ID: "second", Name: "复审", RoleIDs: []string{"missing-role"}}},
				Edges: []SpaceNodeEdge{{From: "first", To: "second", Condition: &SpaceNodeCondition{FieldID: "absent", Equals: json.RawMessage(`true`)}}},
			},
		}},
		Relations: []Relation{{ID: "contains", Name: "使用资产", SourceTypeID: "shot", TargetTypeID: "asset"}},
		Rollups: []SpaceRollup{{ID: "total", Name: "工时合计", SourceTypeID: "asset", Operation: "count",
			Path: []SpaceRollupHop{{RelationID: "bad-relation", Direction: "forward"}}}},
	}
	type finding struct {
		code     string
		location TemplatePublicationLocation
	}
	var findings []finding
	var first error
	visitSpacePublicationIssues(config, func(err error, location TemplatePublicationLocation) bool {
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
		{"invalid_space_field_binding", TemplatePublicationLocation{Section: "types", ID: "asset", Name: "资产", ItemID: "missing-field"}},
		{"invalid_space_form_field", TemplatePublicationLocation{Section: "forms", ID: "asset-form", Name: "资产表单", ItemID: "effort", ItemName: "制作工时"}},
		{"invalid_space_node_role", TemplatePublicationLocation{Section: "workflows", ID: "review", Name: "资产评审", ItemID: "first", ItemName: "初审"}},
		{"invalid_space_node_role", TemplatePublicationLocation{Section: "workflows", ID: "review", Name: "资产评审", ItemID: "second", ItemName: "复审"}},
		{"invalid_space_node_condition", TemplatePublicationLocation{Section: "workflows", ID: "review", Name: "资产评审", ItemID: "first/second", ItemName: "初审 → 复审"}},
		{"invalid_space_relation_type", TemplatePublicationLocation{Section: "relations", ID: "contains", Name: "使用资产"}},
		{"invalid_space_rollup_path", TemplatePublicationLocation{Section: "rollups", ID: "total", Name: "工时合计"}},
	}
	if !reflect.DeepEqual(findings, want) {
		t.Fatalf("findings = %+v, want %+v", findings, want)
	}
	if canonical := validateSpacePublication(config); !reflect.DeepEqual(canonical, first) {
		t.Fatalf("canonical publication error = %+v, first diagnostic = %+v", canonical, first)
	}
}
