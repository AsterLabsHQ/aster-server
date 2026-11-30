package store

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

func TestCrossSpaceFlowPrerequisiteCatalogUsesReceivingWorkflowPermissions(t *testing.T) {
	graph := crossSpaceNodeTargetTestWorkflow()
	status := ProjectWorkflow{ID: "status", Name: "状态流程", Statuses: []WorkflowStatus{
		{ID: "open", Name: "待开始"}, {ID: "review", Name: "审核"}, {ID: "done", Name: "完成"},
	}, Transitions: []ProjectWorkflowTransition{
		{From: "open", To: "review"}, {From: "review", To: "done", RoleIDs: []string{"qa"}, FormID: "approval"},
	}}
	definition := ProjectDefinition{Workflows: []ProjectWorkflow{graph, status}}
	kind := ProjectWorkItemType{ID: "issue", WorkflowIDs: []string{"graph", "status"}}
	catalog := projectCrossSpaceFlowCatalog(4, definition, kind, CrossSpaceRelationEndpoint{TypeID: kind.ID})
	if catalog.revision != 4 || len(catalog.targetWorkflows) != 2 || len(catalog.prerequisiteTargetWorkflows) != 2 {
		t.Fatalf("incorrect receiving workflow catalog: %+v", catalog)
	}
	if got := catalog.prerequisiteTargetWorkflows[0].Nodes; !slices.Equal(got, []CrossSpaceFlowItem{
		{ID: "prepare", Name: "准备"}, {ID: "automatic-first", Name: "联动校验", Automatic: true},
		{ID: "automatic-second", Name: "联动复核", Automatic: true}, {ID: "restricted", Name: "保密复核"},
	}) {
		t.Fatalf("prerequisite target catalog omitted a real receiving node: %+v", got)
	}
	for _, target := range []CrossSpaceFlowTarget{
		{WorkflowID: "graph", NodeID: "prepare"},
		{WorkflowID: "graph", NodeID: "restricted"},
		{WorkflowID: "status", FromStatusID: "review", ToStatusID: "done"},
	} {
		if !crossSpaceFlowRuleTargetAllowed(CrossSpaceFlowRule{Mode: CrossSpaceFlowPrerequisite, Target: target}, catalog) ||
			crossSpaceFlowRuleTargetAllowed(CrossSpaceFlowRule{Target: target}, catalog) {
			t.Fatalf("receiving action should be selectable only as a prerequisite: %+v", target)
		}
	}
	for _, missing := range []CrossSpaceFlowTarget{
		{WorkflowID: "graph", NodeID: "missing"},
		{WorkflowID: "status", FromStatusID: "open", ToStatusID: "done"},
	} {
		if crossSpaceFlowRuleTargetAllowed(CrossSpaceFlowRule{Mode: CrossSpaceFlowPrerequisite, Target: missing}, catalog) {
			t.Fatalf("prerequisite accepted a nonexistent action: %+v", missing)
		}
	}
	scoped := projectCrossSpaceFlowCatalog(4, definition, kind, CrossSpaceRelationEndpoint{TypeID: kind.ID, WorkflowIDs: []string{"status"}})
	if len(scoped.prerequisiteTargetWorkflows) != 1 || scoped.prerequisiteTargetWorkflows[0].ID != "status" {
		t.Fatalf("prerequisite catalog exceeded the approved relation scope: %+v", scoped.prerequisiteTargetWorkflows)
	}
	wrongKind := projectCrossSpaceFlowCatalog(4, definition, kind, CrossSpaceRelationEndpoint{TypeID: "another-type"})
	if wrongKind.revision != 0 || len(wrongKind.prerequisiteTargetWorkflows) != 0 {
		t.Fatalf("a different work item type exposed relation workflow metadata: %+v", wrongKind)
	}
}

func TestCrossSpaceFlowPrerequisiteModeUsesExistingConsentAndIndependentCollisionScope(t *testing.T) {
	workflow := crossSpaceNodeTargetTestWorkflow()
	kind := ProjectWorkItemType{ID: "issue", WorkflowIDs: []string{workflow.ID}}
	catalog := projectCrossSpaceFlowCatalog(1, ProjectDefinition{Workflows: []ProjectWorkflow{workflow}}, kind, CrossSpaceRelationEndpoint{TypeID: kind.ID})
	grant := CrossSpaceFlowGrant{Enabled: true, WorkflowIDs: []string{workflow.ID}, Workflows: catalog.workflows}
	gate := CrossSpaceFlowRule{Name: "前置交付", Mode: CrossSpaceFlowPrerequisite,
		Source: CrossSpaceFlowSource{WorkflowID: workflow.ID, Kind: CrossSpaceFlowNodeCompleted, NodeID: "automatic-first"},
		Target: CrossSpaceFlowTarget{WorkflowID: workflow.ID, NodeID: "restricted"},
	}
	if !crossSpaceFlowRuleValid(gate, grant, catalog, catalog) {
		t.Fatal("prerequisite did not accept consented automatic completion as existing source state")
	}
	withoutAuthorization := grant
	withoutAuthorization.Workflows = slices.Clone(grant.Workflows)
	withoutAuthorization.Workflows[0].Nodes = []CrossSpaceFlowItem{{ID: "prepare", Name: "准备"}}
	if crossSpaceFlowRuleValid(gate, withoutAuthorization, catalog, catalog) {
		t.Fatal("prerequisite skipped explicit source workflow metadata authorization")
	}
	auto := gate
	auto.Mode, auto.Target.NodeID = "", "automatic-second"
	if crossSpaceFlowRuleValid(auto, grant, catalog, catalog) {
		t.Fatal("automatic completion enabled event reentry through an automatic rule")
	}
	auto.Source.NodeID = "prepare"
	gate = auto
	gate.Mode = CrossSpaceFlowPrerequisite
	if rules, err := normalizeCrossSpaceFlowRules([]CrossSpaceFlowRule{auto, gate}, nil); err != nil || len(rules) != 2 {
		t.Fatalf("automatic action and prerequisite collided: %+v %v", rules, err)
	}
	_, err := normalizeCrossSpaceFlowRules([]CrossSpaceFlowRule{gate, gate}, nil)
	requireWorkflowMigrationNodeError(t, err, "invalid_cross_space_flow_rules")
	branch := gate
	branch.Target = CrossSpaceFlowTarget{WorkflowID: "status", FromStatusID: "review", ToStatusID: "approved"}
	anotherBranch := branch
	anotherBranch.Target.ToStatusID = "rejected"
	if rules, err := normalizeCrossSpaceFlowRules([]CrossSpaceFlowRule{branch, anotherBranch}, nil); err != nil || len(rules) != 2 {
		t.Fatalf("each manual transition branch can have its own prerequisite: %+v %v", rules, err)
	}
	branch.Mode, anotherBranch.Mode = "", ""
	_, err = normalizeCrossSpaceFlowRules([]CrossSpaceFlowRule{branch, anotherBranch}, nil)
	requireWorkflowMigrationNodeError(t, err, "invalid_cross_space_flow_rules")
	unsupported := gate
	unsupported.Mode = "automatic"
	_, err = normalizeCrossSpaceFlowRules([]CrossSpaceFlowRule{unsupported}, nil)
	requireWorkflowMigrationNodeError(t, err, "invalid_cross_space_flow_rules")
	legacy, err := json.Marshal(auto)
	if err != nil || bytes.Contains(legacy, []byte("\"mode\"")) {
		t.Fatalf("legacy automatic rule unexpectedly acquired a new serialized mode: %s %v", legacy, err)
	}
}
