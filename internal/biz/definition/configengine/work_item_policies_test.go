package configengine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func sampleSprintDefinition() ProjectDefinition {
	one := 1
	return ProjectDefinition{
		Revision: 1,
		Types: []ProjectWorkItemType{
			{
				ID: "iteration", Key: "iteration", Name: "迭代",
				WorkflowIDs: []string{"iter-flow"}, DefaultWorkflowID: "iter-flow",
				Sprint: &SprintSettings{ItemRelationIDs: []string{"iter_req", "bug_iter"}},
			},
			{
				ID: "requirement", Key: "requirement", Name: "需求",
				WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
			},
			{
				ID: "bug", Key: "bug", Name: "缺陷",
				WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
			},
		},
		Workflows: []ProjectWorkflow{
			{
				ID: "iter-flow", Key: "iter-flow", Name: "迭代流程", InitialStatusID: "planned",
				Statuses: []WorkflowStatus{
					{ID: "planned", Name: "未开始", Category: "todo"},
					{ID: "active", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
				Transitions: []ProjectWorkflowTransition{
					{From: "planned", To: "active"},
					{From: "active", To: "done"},
					{From: "done", To: "active"},
					{From: "active", To: "planned"},
				},
			},
			{
				ID: "item-flow", Key: "item-flow", Name: "工作项流程", InitialStatusID: "todo",
				Statuses: []WorkflowStatus{
					{ID: "todo", Name: "待处理", Category: "todo"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
				Transitions: []ProjectWorkflowTransition{{From: "todo", To: "done"}},
			},
		},
		Relations: []Relation{
			{
				ID: "iter_req", Name: "迭代需求", ReverseName: "所属迭代",
				SourceTypeID: "iteration", TargetTypeID: "requirement", TargetMax: &one,
			},
			{
				ID: "bug_iter", Name: "所属迭代", ReverseName: "迭代缺陷",
				SourceTypeID: "bug", TargetTypeID: "iteration", SourceMax: &one,
			},
		},
	}
}

func TestSprintSettingsValidation(t *testing.T) {
	one := 1
	two := 2

	valid := sampleSprintDefinition()
	if err := NormalizeProjectDefinition(&valid); err != nil {
		t.Fatalf("valid sprint definition failed normalize: %v", err)
	}
	if err := ValidateProjectConfigSprintSettings(MaterializeProjectDefinition(valid), &valid); err != nil {
		t.Fatalf("valid sprint definition failed sprint validation: %v", err)
	}
	var validIssues []error
	visitProjectPublicationIssues(valid, func(err error, _ TemplatePublicationLocation) bool {
		validIssues = append(validIssues, err)
		return true
	})
	if len(validIssues) != 0 {
		t.Fatalf("valid sprint definition produced publication issues: %v", validIssues)
	}

	cases := []struct {
		name   string
		mutate func(*ProjectDefinition)
	}{
		{
			name: "task type cannot be sprint",
			mutate: func(def *ProjectDefinition) {
				def.Types[0].IsTask = true
			},
		},
		{
			name: "node flow workflow rejected",
			mutate: func(def *ProjectDefinition) {
				def.Workflows = append(def.Workflows, ProjectWorkflow{
					ID: "node-flow", Key: "node-flow", Name: "节点流",
					NodeFlow: &ProjectNodeFlow{
						StartNodeID: "n1",
						Nodes:       []ProjectWorkflowNode{{ID: "n1", Name: "节点一"}},
					},
				})
				def.Types[0].WorkflowIDs = append(def.Types[0].WorkflowIDs, "node-flow")
			},
		},
		{
			name: "empty itemRelationIds rejected",
			mutate: func(def *ProjectDefinition) {
				def.Types[0].Sprint = &SprintSettings{ItemRelationIDs: []string{}}
			},
		},
		{
			name: "more than 10 relations rejected",
			mutate: func(def *ProjectDefinition) {
				ids := make([]string, 0, MaxSprintItemRelations+1)
				def.Relations = nil
				for i := range MaxSprintItemRelations + 1 {
					typeID := fmt.Sprintf("item-%d", i)
					relID := fmt.Sprintf("rel-%d", i)
					def.Types = append(def.Types, ProjectWorkItemType{
						ID: typeID, Key: typeID, Name: typeID,
						WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
					})
					def.Relations = append(def.Relations, Relation{
						ID: relID, Name: relID, ReverseName: relID,
						SourceTypeID: "iteration", TargetTypeID: typeID, TargetMax: &one,
					})
					ids = append(ids, relID)
				}
				def.Types[0].Sprint = &SprintSettings{ItemRelationIDs: ids}
			},
		},
		{
			name: "duplicate relation rejected",
			mutate: func(def *ProjectDefinition) {
				def.Types[0].Sprint = &SprintSettings{ItemRelationIDs: []string{"iter_req", "iter_req"}}
			},
		},
		{
			name: "unknown relation rejected",
			mutate: func(def *ProjectDefinition) {
				def.Types[0].Sprint = &SprintSettings{ItemRelationIDs: []string{"missing_rel"}}
			},
		},
		{
			name: "self relation rejected",
			mutate: func(def *ProjectDefinition) {
				def.Relations = append(def.Relations, Relation{
					ID: "iter_self", Name: "自关联", ReverseName: "自关联",
					SourceTypeID: "iteration", TargetTypeID: "iteration", TargetMax: &one,
				})
				def.Types[0].Sprint = &SprintSettings{ItemRelationIDs: []string{"iter_self"}}
			},
		},
		{
			name: "source sprint requires targetMax 1",
			mutate: func(def *ProjectDefinition) {
				def.Relations[0].TargetMax = &two
			},
		},
		{
			name: "source sprint missing targetMax rejected",
			mutate: func(def *ProjectDefinition) {
				def.Relations[0].TargetMax = nil
			},
		},
		{
			name: "target sprint requires sourceMax 1",
			mutate: func(def *ProjectDefinition) {
				def.Relations[1].SourceMax = nil
			},
		},
		{
			name: "relation claimed by two sprint types rejected",
			mutate: func(def *ProjectDefinition) {
				def.Types = append(def.Types, ProjectWorkItemType{
					ID: "release", Key: "release", Name: "版本",
					WorkflowIDs: []string{"iter-flow"}, DefaultWorkflowID: "iter-flow",
					Sprint: &SprintSettings{ItemRelationIDs: []string{"iter_req"}},
				})
			},
		},
		{
			name: "item type reached by two sprint relations rejected",
			mutate: func(def *ProjectDefinition) {
				def.Types = append(def.Types, ProjectWorkItemType{
					ID: "release", Key: "release", Name: "版本",
					WorkflowIDs: []string{"iter-flow"}, DefaultWorkflowID: "iter-flow",
					Sprint: &SprintSettings{ItemRelationIDs: []string{"rel_req"}},
				})
				def.Relations = append(def.Relations, Relation{
					ID: "rel_req", Name: "版本需求", ReverseName: "所属版本",
					SourceTypeID: "release", TargetTypeID: "requirement", TargetMax: &one,
				})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def := sampleSprintDefinition()
			tc.mutate(&def)
			err := ValidateProjectConfigSprintSettings(MaterializeProjectDefinition(def), &def)
			if !errs.HasCode(err, "invalid_sprint_settings") {
				t.Fatalf("expected invalid_sprint_settings, got %v", err)
			}
			var foundIssue bool
			visitProjectPublicationIssues(def, func(err error, _ TemplatePublicationLocation) bool {
				if errs.HasCode(err, "invalid_sprint_settings") {
					foundIssue = true
				}
				return foundIssue
			})
			if !foundIssue {
				t.Fatalf("expected publication issue invalid_sprint_settings")
			}
		})
	}
}

func TestSprintSettingsPreservationAndOmission(t *testing.T) {
	withSprint := sampleSprintDefinition()
	cfg := MaterializeProjectDefinition(withSprint)
	if cfg.Types[0].Sprint == nil || !slices.Equal(cfg.Types[0].Sprint.ItemRelationIDs, []string{"iter_req", "bug_iter"}) {
		t.Fatalf("materialized config lost sprint settings: %+v", cfg.Types[0].Sprint)
	}

	// Rewriting component IDs during import updates sprint itemRelationIds.
	rewritten := rewriteProjectImportDefinition(withSprint.Types[0], "iteration", "iteration", "迭代", func(kind, id string) string {
		if kind == projectDefinitionRelation {
			return id + "_copy"
		}
		return id
	}).(ProjectWorkItemType)
	if rewritten.Sprint == nil ||
		!slices.Equal(rewritten.Sprint.ItemRelationIDs, []string{"iter_req_copy", "bug_iter_copy"}) {
		t.Fatalf("import rewrite did not rewrite sprint relations: %+v", rewritten.Sprint)
	}
	// Original definition must not be mutated by rewrite.
	if !slices.Equal(withSprint.Types[0].Sprint.ItemRelationIDs, []string{"iter_req", "bug_iter"}) {
		t.Fatalf("import rewrite mutated source definition: %+v", withSprint.Types[0].Sprint)
	}

	// A definition without sprint keeps its exact JSON with no "sprint" key.
	plain := sampleSprintDefinition()
	plain.Types[0].Sprint = nil
	if err := NormalizeProjectDefinition(&plain); err != nil {
		t.Fatalf("normalize plain definition failed: %v", err)
	}
	rawDef, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDef), `"sprint"`) {
		t.Fatalf("definition without sprint unexpectedly emitted sprint key: %s", rawDef)
	}
	plainCfg := MaterializeProjectDefinition(plain)
	rawCfg, err := json.Marshal(plainCfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), `"sprint"`) {
		t.Fatalf("materialized config without sprint unexpectedly emitted sprint key: %s", rawCfg)
	}
}
