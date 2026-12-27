package configengine

import (
	"errors"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func requireFlowTargetErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var got *errs.Error
	if !errors.As(err, &got) || got.Code != code {
		t.Fatalf("got %v, want issue code %s", err, code)
	}
}

func crossSpaceNodeTargetTestWorkflow() ProjectWorkflow {
	return ProjectWorkflow{ID: "graph", Key: "graph", Name: "节点流程", InitialStatusID: "draft",
		Statuses: []WorkflowStatus{
			{ID: "draft", Name: "待开始", Category: "todo"},
			{ID: "active", Name: "处理中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		NodeFlow: &ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []ProjectWorkflowNode{
				{ID: "prepare", Name: "准备", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"qa"}},
				{ID: "automatic-first", Name: "联动校验", Completion: automaticNodeCompletion, AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal},
				{ID: "automatic-second", Name: "联动复核", Completion: automaticNodeCompletion, AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal},
				{ID: "restricted", Name: "保密复核", Completion: "all", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"qa"}, Restricted: true},
			},
			Edges: []ProjectNodeEdge{
				{From: "prepare", To: "automatic-first"}, {From: "automatic-first", To: "automatic-second"},
				{From: "automatic-second", To: "restricted"},
			},
		},
	}
}

func TestAutomaticNodeDraftAndPublicationProtectMode(t *testing.T) {
	config := func() ProjectDefinition {
		return ProjectDefinition{Workflows: []ProjectWorkflow{crossSpaceNodeTargetTestWorkflow()},
			Roles:         []ProjectRoleDefinition{{ID: "qa", Key: "qa", Name: "质检"}},
			NodeResources: []ProjectNodeResource{{ID: "manual", Key: "manual", Name: "手动处理", Completion: "all", RoleIDs: []string{"qa"}}},
		}
	}
	valid := config()
	if err := normalizeProjectDefinition(&valid); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectPublication(valid); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*ProjectWorkflowNode)
	}{
		{"roles", func(node *ProjectWorkflowNode) { node.RoleIDs = []string{"qa"} }},
		{"form", func(node *ProjectWorkflowNode) { node.FormID = "verify-form" }},
		{"restriction", func(node *ProjectWorkflowNode) { node.Restricted = true }},
		{"existing resource", func(node *ProjectWorkflowNode) { node.ResourceID = "manual" }},
		{"unknown resource", func(node *ProjectWorkflowNode) { node.ResourceID = "unknown" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			draft := config()
			test.change(&draft.Workflows[0].NodeFlow.Nodes[1])
			requireFlowTargetErrorCode(t, normalizeProjectDefinition(&draft), "invalid_project_automatic_node")
			_, err := validateProjectNodeFlowGraph(draft.Workflows[0], TemplatePublicationLocation{})
			requireFlowTargetErrorCode(t, err, "invalid_project_automatic_node")
		})
	}
	manual := config()
	manual.Workflows[0].NodeFlow.Nodes[0].RoleIDs = nil
	if err := normalizeProjectDefinition(&manual); err != nil {
		t.Fatal(err)
	}
	requireFlowTargetErrorCode(t, validateProjectPublication(manual), "invalid_project_node_role")
	resource := config()
	resource.NodeResources[0].Completion = automaticNodeCompletion
	requireFlowTargetErrorCode(t, normalizeProjectDefinition(&resource), "invalid_project_node_resource")
}

func TestCrossSpaceFlowAutomaticNodeChoicesAndRules(t *testing.T) {
	workflow := crossSpaceNodeTargetTestWorkflow()
	source := ProjectCrossSpaceFlowWorkflow(workflow, false)
	target := ProjectCrossSpaceFlowWorkflow(workflow, true)
	wantNodes := []crossspacemodel.CrossSpaceFlowItem{
		{ID: "automatic-first", Name: "联动校验", Automatic: true}, {ID: "automatic-second", Name: "联动复核", Automatic: true},
	}
	if !slices.Equal(target.Nodes, wantNodes) || !slices.Equal(source.Nodes, append([]crossspacemodel.CrossSpaceFlowItem{{ID: "prepare", Name: "准备"}}, wantNodes...)) {
		t.Fatalf("unexpected source or automatic destination nodes: %+v %+v", source.Nodes, target.Nodes)
	}
	trigger := crossspacemodel.CrossSpaceFlowSource{WorkflowID: "graph", Kind: crossspacemodel.CrossSpaceFlowNodeActivated, NodeID: "automatic-first"}
	sourceWorkflows := []crossspacemodel.CrossSpaceFlowWorkflow{source}
	if !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(crossspacemodel.CrossSpaceFlowRule{Source: trigger}, sourceWorkflows) {
		t.Fatal("automatic node arrival was removed from triggers")
	}
	trigger.Kind = crossspacemodel.CrossSpaceFlowNodeCompleted
	if crossspacemodel.CrossSpaceFlowRuleSourceAllowed(crossspacemodel.CrossSpaceFlowRule{Source: trigger}, sourceWorkflows) {
		t.Fatal("automatic node completion was offered as a relay trigger")
	}
	if !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(crossspacemodel.CrossSpaceFlowRule{Source: trigger, Mode: crossspacemodel.CrossSpaceFlowPrerequisite}, sourceWorkflows) {
		t.Fatal("automatic node completion was removed from prerequisite conditions")
	}
	trigger.NodeID = "prepare"
	if !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(crossspacemodel.CrossSpaceFlowRule{Source: trigger}, sourceWorkflows) {
		t.Fatal("manual node completion trigger was removed")
	}
	oldGrant := crossspacemodel.CrossSpaceFlowGrant{Enabled: true, WorkflowIDs: []string{"graph"}, Workflows: []crossspacemodel.CrossSpaceFlowWorkflow{source}}
	workflow.NodeFlow.Nodes[0].Completion, workflow.NodeFlow.Nodes[0].RoleIDs = automaticNodeCompletion, nil
	current := ProjectCrossSpaceFlowWorkflow(workflow, false)
	if crossspacemodel.CrossSpaceFlowGrantCurrent(oldGrant, crossspacemodel.FlowCatalog{Workflows: []crossspacemodel.CrossSpaceFlowWorkflow{current}}) {
		t.Fatal("changing a node's completion mode retained the obsolete authorization")
	}
	first := crossspacemodel.CrossSpaceFlowRule{Name: "校验", Source: trigger, Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "graph", NodeID: "automatic-first"}}
	second := crossspacemodel.CrossSpaceFlowRule{Name: "复核", Source: trigger, Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "graph", NodeID: "automatic-second"}}
	if rules, err := crossspacemodel.NormalizeCrossSpaceFlowRules([]crossspacemodel.CrossSpaceFlowRule{first, second}, nil); err != nil || len(rules) != 2 {
		t.Fatalf("distinct node targets were treated as duplicate guards: %+v, %v", rules, err)
	}
	_, err := crossspacemodel.NormalizeCrossSpaceFlowRules([]crossspacemodel.CrossSpaceFlowRule{first, first}, nil)
	requireFlowTargetErrorCode(t, err, "invalid_cross_space_flow_rules")
	for _, malformed := range []crossspacemodel.CrossSpaceFlowTarget{
		{WorkflowID: "graph", NodeID: "automatic-first", FromStatusID: "draft", ToStatusID: "done"},
		{WorkflowID: "graph", NodeID: "invalid node"},
		{WorkflowID: "graph", FromStatusID: "draft"},
	} {
		first.Target = malformed
		_, err := crossspacemodel.NormalizeCrossSpaceFlowRules([]crossspacemodel.CrossSpaceFlowRule{first}, nil)
		requireFlowTargetErrorCode(t, err, "invalid_cross_space_flow_rules")
	}
	if !crossspacemodel.CrossSpaceFlowTargetAllowed(second.Target, []crossspacemodel.CrossSpaceFlowWorkflow{target}) ||
		crossspacemodel.CrossSpaceFlowTargetAllowed(crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "graph", NodeID: "prepare"}, []crossspacemodel.CrossSpaceFlowWorkflow{source}) {
		t.Fatal("exact eligible node target validation failed")
	}
	if !crossspacemodel.CrossSpaceFlowTargetAllowed(crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "status", FromStatusID: "open", ToStatusID: "done"},
		[]crossspacemodel.CrossSpaceFlowWorkflow{{ID: "status", Transitions: []crossspacemodel.CrossSpaceFlowTransition{{From: "open", To: "done"}}}}) {
		t.Fatal("valid status targets were lost")
	}
}

func TestAutomaticDeliverableNodeConfigurationAndCrossSpaceTargets(t *testing.T) {
	config := func() ProjectDefinition {
		workflow := crossSpaceNodeTargetTestWorkflow()
		node := &workflow.NodeFlow.Nodes[1]
		node.AutoCompleteOnDeliverables = true
		node.PlanDeliverables = &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{
			{ID: "proof", TargetTypeID: "evidence", Title: "验收材料", RequireCompletion: true},
			{ID: "appendix", TargetTypeID: "evidence", Title: "附录"},
		}}
		return ProjectDefinition{Workflows: []ProjectWorkflow{workflow}, Roles: []ProjectRoleDefinition{{ID: "qa", Key: "qa", Name: "质检"}},
			Types: []ProjectWorkItemType{{ID: "evidence", Key: "evidence", Name: "材料"}}}
	}
	valid := config()
	if err := normalizeProjectDefinition(&valid); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectPublication(valid); err != nil {
		t.Fatal(err)
	}
	workflow := valid.Workflows[0]
	node := workflow.NodeFlow.Nodes[1]
	if CrossSpaceFlowAutomaticNode(node) {
		t.Fatal("delivery-driven node passed the external completion runtime guard")
	}
	external := ProjectCrossSpaceFlowWorkflow(workflow, true)
	prerequisite := ProjectCrossSpaceFlowPrerequisiteTarget(workflow)
	destination := crossspacemodel.CrossSpaceFlowTarget{WorkflowID: workflow.ID, NodeID: node.ID}
	if crossspacemodel.CrossSpaceFlowTargetAllowed(destination, []crossspacemodel.CrossSpaceFlowWorkflow{external}) ||
		!crossspacemodel.CrossSpaceFlowPrerequisiteTargetAllowed(destination, []crossspacemodel.CrossSpaceFlowWorkflow{prerequisite}) {
		t.Fatalf("unexpected completion or prerequisite target selection: %+v, %+v", external.Nodes, prerequisite.Nodes)
	}
	destination.NodeID = "automatic-second"
	if !crossspacemodel.CrossSpaceFlowTargetAllowed(destination, []crossspacemodel.CrossSpaceFlowWorkflow{external}) {
		t.Fatal("external automatic node was removed from completion targets")
	}
	sources := []crossspacemodel.CrossSpaceFlowWorkflow{ProjectCrossSpaceFlowWorkflow(workflow, false)}
	observed := crossspacemodel.CrossSpaceFlowSource{WorkflowID: workflow.ID, Kind: crossspacemodel.CrossSpaceFlowNodeCompleted, NodeID: node.ID}
	if crossspacemodel.CrossSpaceFlowRuleSourceAllowed(crossspacemodel.CrossSpaceFlowRule{Source: observed}, sources) ||
		!crossspacemodel.CrossSpaceFlowRuleSourceAllowed(crossspacemodel.CrossSpaceFlowRule{Source: observed, Mode: crossspacemodel.CrossSpaceFlowPrerequisite}, sources) {
		t.Fatalf("completion observation did not preserve automatic-node relay restrictions: %+v", sources)
	}
	for _, test := range []struct {
		name   string
		code   string
		change func(*ProjectWorkflowNode)
	}{
		{"manual node", "invalid_project_plan_deliverable_automatic_node", func(node *ProjectWorkflowNode) { node.Completion, node.RoleIDs = "any", []string{"qa"} }},
		{"empty binding", "invalid_project_plan_deliverable_automatic_node", func(node *ProjectWorkflowNode) { node.PlanDeliverables = nil }},
		{"only optional", "invalid_project_plan_deliverable_automatic_node", func(node *ProjectWorkflowNode) { node.PlanDeliverables.Generate[0].RequireCompletion = false }},
		{"manual field", "invalid_project_plan_deliverable_automatic_node", func(node *ProjectWorkflowNode) { node.PlanDeliverables.FieldIDs = []string{"signoff"} }},
		{"manual relation", "invalid_project_plan_deliverable_automatic_node", func(node *ProjectWorkflowNode) {
			node.PlanDeliverables.Relations = []ProjectPlanDeliverableRelation{{RelationID: "signoff", Direction: recordLinkOutbound}}
		}},
		{"external trigger with generation", "invalid_space_plan_deliverables", func(node *ProjectWorkflowNode) { node.AutoCompleteOnDeliverables = false }},
		{"automatic milestone", "invalid_project_node_milestone", func(node *ProjectWorkflowNode) { node.Milestone = true }},
		{"automatic with owner role", "invalid_project_automatic_node", func(node *ProjectWorkflowNode) { node.RoleIDs = []string{"qa"} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			draft := config()
			modified := &draft.Workflows[0].NodeFlow.Nodes[1]
			test.change(modified)
			requireFlowTargetErrorCode(t, normalizeProjectDefinition(&draft), test.code)
			location, err := validateProjectNodeFlowGraph(draft.Workflows[0], TemplatePublicationLocation{Section: "workflows", ID: workflow.ID})
			requireFlowTargetErrorCode(t, err, test.code)
			if location.ItemID != modified.ID {
				t.Fatalf("publication issue did not identify the node: %+v", location)
			}
		})
	}
}
