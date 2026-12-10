package configengine

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/crossspacekit"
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
	catalog := ProjectCrossSpaceFlowCatalog(4, definition, kind, crossspacekit.CrossSpaceRelationEndpoint{TypeID: kind.ID})
	if catalog.Revision != 4 || len(catalog.TargetWorkflows) != 2 || len(catalog.PrerequisiteTargetWorkflows) != 2 {
		t.Fatalf("incorrect receiving workflow catalog: %+v", catalog)
	}
	if got := catalog.PrerequisiteTargetWorkflows[0].Nodes; !slices.Equal(got, []crossspacekit.CrossSpaceFlowItem{
		{ID: "prepare", Name: "准备"}, {ID: "automatic-first", Name: "联动校验", Automatic: true},
		{ID: "automatic-second", Name: "联动复核", Automatic: true}, {ID: "restricted", Name: "保密复核"},
	}) {
		t.Fatalf("prerequisite target catalog omitted a real receiving node: %+v", got)
	}
	for _, target := range []crossspacekit.CrossSpaceFlowTarget{
		{WorkflowID: "graph", NodeID: "prepare"},
		{WorkflowID: "graph", NodeID: "restricted"},
		{WorkflowID: "status", FromStatusID: "review", ToStatusID: "done"},
	} {
		if !crossspacekit.CrossSpaceFlowRuleTargetAllowed(crossspacekit.CrossSpaceFlowRule{Mode: crossspacekit.CrossSpaceFlowPrerequisite, Target: target}, catalog) ||
			crossspacekit.CrossSpaceFlowRuleTargetAllowed(crossspacekit.CrossSpaceFlowRule{Target: target}, catalog) {
			t.Fatalf("receiving action should be selectable only as a prerequisite: %+v", target)
		}
	}
	for _, missing := range []crossspacekit.CrossSpaceFlowTarget{
		{WorkflowID: "graph", NodeID: "missing"},
		{WorkflowID: "status", FromStatusID: "open", ToStatusID: "done"},
	} {
		if crossspacekit.CrossSpaceFlowRuleTargetAllowed(crossspacekit.CrossSpaceFlowRule{Mode: crossspacekit.CrossSpaceFlowPrerequisite, Target: missing}, catalog) {
			t.Fatalf("prerequisite accepted a nonexistent action: %+v", missing)
		}
	}
	scoped := ProjectCrossSpaceFlowCatalog(4, definition, kind, crossspacekit.CrossSpaceRelationEndpoint{TypeID: kind.ID, WorkflowIDs: []string{"status"}})
	if len(scoped.PrerequisiteTargetWorkflows) != 1 || scoped.PrerequisiteTargetWorkflows[0].ID != "status" {
		t.Fatalf("prerequisite catalog exceeded the approved relation scope: %+v", scoped.PrerequisiteTargetWorkflows)
	}
	wrongKind := ProjectCrossSpaceFlowCatalog(4, definition, kind, crossspacekit.CrossSpaceRelationEndpoint{TypeID: "another-type"})
	if wrongKind.Revision != 0 || len(wrongKind.PrerequisiteTargetWorkflows) != 0 {
		t.Fatalf("a different work item type exposed relation workflow metadata: %+v", wrongKind)
	}
}

func TestCrossSpaceFlowPrerequisiteModeUsesExistingConsentAndIndependentCollisionScope(t *testing.T) {
	workflow := crossSpaceNodeTargetTestWorkflow()
	kind := ProjectWorkItemType{ID: "issue", WorkflowIDs: []string{workflow.ID}}
	catalog := ProjectCrossSpaceFlowCatalog(1, ProjectDefinition{Workflows: []ProjectWorkflow{workflow}}, kind, crossspacekit.CrossSpaceRelationEndpoint{TypeID: kind.ID})
	grant := crossspacekit.CrossSpaceFlowGrant{Enabled: true, WorkflowIDs: []string{workflow.ID}, Workflows: catalog.Workflows}
	gate := crossspacekit.CrossSpaceFlowRule{Name: "前置交付", Mode: crossspacekit.CrossSpaceFlowPrerequisite,
		Source: crossspacekit.CrossSpaceFlowSource{WorkflowID: workflow.ID, Kind: crossspacekit.CrossSpaceFlowNodeCompleted, NodeID: "automatic-first"},
		Target: crossspacekit.CrossSpaceFlowTarget{WorkflowID: workflow.ID, NodeID: "restricted"},
	}
	if !crossspacekit.CrossSpaceFlowRuleValid(gate, grant, catalog, catalog) {
		t.Fatal("prerequisite did not accept consented automatic completion as existing source state")
	}
	withoutAuthorization := grant
	withoutAuthorization.Workflows = slices.Clone(grant.Workflows)
	withoutAuthorization.Workflows[0].Nodes = []crossspacekit.CrossSpaceFlowItem{{ID: "prepare", Name: "准备"}}
	if crossspacekit.CrossSpaceFlowRuleValid(gate, withoutAuthorization, catalog, catalog) {
		t.Fatal("prerequisite skipped explicit source workflow metadata authorization")
	}
	auto := gate
	auto.Mode, auto.Target.NodeID = "", "automatic-second"
	if crossspacekit.CrossSpaceFlowRuleValid(auto, grant, catalog, catalog) {
		t.Fatal("automatic completion enabled event reentry through an automatic rule")
	}
	auto.Source.NodeID = "prepare"
	gate = auto
	gate.Mode = crossspacekit.CrossSpaceFlowPrerequisite
	if rules, err := crossspacekit.NormalizeCrossSpaceFlowRules([]crossspacekit.CrossSpaceFlowRule{auto, gate}, nil); err != nil || len(rules) != 2 {
		t.Fatalf("automatic action and prerequisite collided: %+v %v", rules, err)
	}
	_, err := crossspacekit.NormalizeCrossSpaceFlowRules([]crossspacekit.CrossSpaceFlowRule{gate, gate}, nil)
	requireFlowTargetErrorCode(t, err, "invalid_cross_space_flow_rules")
	branch := gate
	branch.Target = crossspacekit.CrossSpaceFlowTarget{WorkflowID: "status", FromStatusID: "review", ToStatusID: "approved"}
	anotherBranch := branch
	anotherBranch.Target.ToStatusID = "rejected"
	if rules, err := crossspacekit.NormalizeCrossSpaceFlowRules([]crossspacekit.CrossSpaceFlowRule{branch, anotherBranch}, nil); err != nil || len(rules) != 2 {
		t.Fatalf("each manual transition branch can have its own prerequisite: %+v %v", rules, err)
	}
	branch.Mode, anotherBranch.Mode = "", ""
	_, err = crossspacekit.NormalizeCrossSpaceFlowRules([]crossspacekit.CrossSpaceFlowRule{branch, anotherBranch}, nil)
	requireFlowTargetErrorCode(t, err, "invalid_cross_space_flow_rules")
	unsupported := gate
	unsupported.Mode = "automatic"
	_, err = crossspacekit.NormalizeCrossSpaceFlowRules([]crossspacekit.CrossSpaceFlowRule{unsupported}, nil)
	requireFlowTargetErrorCode(t, err, "invalid_cross_space_flow_rules")
	legacy, err := json.Marshal(auto)
	if err != nil || bytes.Contains(legacy, []byte("\"mode\"")) {
		t.Fatalf("legacy automatic rule unexpectedly acquired a new serialized mode: %s %v", legacy, err)
	}
}
