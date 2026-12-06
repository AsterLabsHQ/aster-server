package store

import (
	"slices"
	"testing"
	"time"
)

func crossSpaceNodeTargetTestWorkflow() ProjectWorkflow {
	return ProjectWorkflow{ID: "graph", Key: "graph", Name: "节点流程", InitialStatusID: "draft",
		Statuses: []WorkflowStatus{
			{ID: "draft", Name: "待开始", Category: "todo"},
			{ID: "active", Name: "处理中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		NodeFlow: &ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []ProjectWorkflowNode{
				{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"qa"}},
				{ID: "automatic-first", Name: "联动校验", Completion: automaticNodeCompletion},
				{ID: "automatic-second", Name: "联动复核", Completion: automaticNodeCompletion},
				{ID: "restricted", Name: "保密复核", Completion: "all", RoleIDs: []string{"qa"}, Restricted: true},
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
			requireWorkflowMigrationNodeError(t, normalizeProjectDefinition(&draft), "invalid_project_automatic_node")
			_, err := validateProjectNodeFlowGraph(draft.Workflows[0], TemplatePublicationLocation{})
			requireWorkflowMigrationNodeError(t, err, "invalid_project_automatic_node")
		})
	}
	manual := config()
	manual.Workflows[0].NodeFlow.Nodes[0].RoleIDs = nil
	if err := normalizeProjectDefinition(&manual); err != nil {
		t.Fatal(err)
	}
	requireWorkflowMigrationNodeError(t, validateProjectPublication(manual), "invalid_project_node_role")
	resource := config()
	resource.NodeResources[0].Completion = automaticNodeCompletion
	requireWorkflowMigrationNodeError(t, normalizeProjectDefinition(&resource), "invalid_project_node_resource")
}

func TestCrossSpaceFlowAutomaticNodeChoicesAndRules(t *testing.T) {
	workflow := crossSpaceNodeTargetTestWorkflow()
	source := projectCrossSpaceFlowWorkflow(workflow, false)
	target := projectCrossSpaceFlowWorkflow(workflow, true)
	wantNodes := []CrossSpaceFlowItem{
		{ID: "automatic-first", Name: "联动校验", Automatic: true}, {ID: "automatic-second", Name: "联动复核", Automatic: true},
	}
	if !slices.Equal(target.Nodes, wantNodes) || !slices.Equal(source.Nodes, append([]CrossSpaceFlowItem{{ID: "prepare", Name: "准备"}}, wantNodes...)) {
		t.Fatalf("unexpected source or automatic destination nodes: %+v %+v", source.Nodes, target.Nodes)
	}
	trigger := CrossSpaceFlowSource{WorkflowID: "graph", Kind: CrossSpaceFlowNodeActivated, NodeID: "automatic-first"}
	sourceWorkflows := []CrossSpaceFlowWorkflow{source}
	if !crossSpaceFlowRuleSourceAllowed(CrossSpaceFlowRule{Source: trigger}, sourceWorkflows) {
		t.Fatal("automatic node arrival was removed from triggers")
	}
	trigger.Kind = CrossSpaceFlowNodeCompleted
	if crossSpaceFlowRuleSourceAllowed(CrossSpaceFlowRule{Source: trigger}, sourceWorkflows) {
		t.Fatal("automatic node completion was offered as a relay trigger")
	}
	if !crossSpaceFlowRuleSourceAllowed(CrossSpaceFlowRule{Source: trigger, Mode: CrossSpaceFlowPrerequisite}, sourceWorkflows) {
		t.Fatal("automatic node completion was removed from prerequisite conditions")
	}
	trigger.NodeID = "prepare"
	if !crossSpaceFlowRuleSourceAllowed(CrossSpaceFlowRule{Source: trigger}, sourceWorkflows) {
		t.Fatal("manual node completion trigger was removed")
	}
	oldGrant := CrossSpaceFlowGrant{Enabled: true, WorkflowIDs: []string{"graph"}, Workflows: []CrossSpaceFlowWorkflow{source}}
	workflow.NodeFlow.Nodes[0].Completion, workflow.NodeFlow.Nodes[0].RoleIDs = automaticNodeCompletion, nil
	current := projectCrossSpaceFlowWorkflow(workflow, false)
	if crossSpaceFlowGrantCurrent(oldGrant, crossSpaceFlowCatalog{workflows: []CrossSpaceFlowWorkflow{current}}) {
		t.Fatal("changing a node's completion mode retained the obsolete authorization")
	}
	first := CrossSpaceFlowRule{Name: "校验", Source: trigger, Target: CrossSpaceFlowTarget{WorkflowID: "graph", NodeID: "automatic-first"}}
	second := CrossSpaceFlowRule{Name: "复核", Source: trigger, Target: CrossSpaceFlowTarget{WorkflowID: "graph", NodeID: "automatic-second"}}
	if rules, err := normalizeCrossSpaceFlowRules([]CrossSpaceFlowRule{first, second}, nil); err != nil || len(rules) != 2 {
		t.Fatalf("distinct node targets were treated as duplicate guards: %+v, %v", rules, err)
	}
	_, err := normalizeCrossSpaceFlowRules([]CrossSpaceFlowRule{first, first}, nil)
	requireWorkflowMigrationNodeError(t, err, "invalid_cross_space_flow_rules")
	for _, malformed := range []CrossSpaceFlowTarget{
		{WorkflowID: "graph", NodeID: "automatic-first", FromStatusID: "draft", ToStatusID: "done"},
		{WorkflowID: "graph", NodeID: "invalid node"},
		{WorkflowID: "graph", FromStatusID: "draft"},
	} {
		first.Target = malformed
		_, err := normalizeCrossSpaceFlowRules([]CrossSpaceFlowRule{first}, nil)
		requireWorkflowMigrationNodeError(t, err, "invalid_cross_space_flow_rules")
	}
	if !crossSpaceFlowTargetAllowed(second.Target, []CrossSpaceFlowWorkflow{target}) ||
		crossSpaceFlowTargetAllowed(CrossSpaceFlowTarget{WorkflowID: "graph", NodeID: "prepare"}, []CrossSpaceFlowWorkflow{source}) {
		t.Fatal("exact eligible node target validation failed")
	}
	if !crossSpaceFlowTargetAllowed(CrossSpaceFlowTarget{WorkflowID: "status", FromStatusID: "open", ToStatusID: "done"},
		[]CrossSpaceFlowWorkflow{{ID: "status", Transitions: []CrossSpaceFlowTransition{{From: "open", To: "done"}}}}) {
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
	if crossSpaceFlowAutomaticNode(node) {
		t.Fatal("delivery-driven node passed the external completion runtime guard")
	}
	external := projectCrossSpaceFlowWorkflow(workflow, true)
	prerequisite := projectCrossSpaceFlowPrerequisiteTarget(workflow)
	destination := CrossSpaceFlowTarget{WorkflowID: workflow.ID, NodeID: node.ID}
	if crossSpaceFlowTargetAllowed(destination, []CrossSpaceFlowWorkflow{external}) ||
		!crossSpaceFlowPrerequisiteTargetAllowed(destination, []CrossSpaceFlowWorkflow{prerequisite}) {
		t.Fatalf("unexpected completion or prerequisite target selection: %+v, %+v", external.Nodes, prerequisite.Nodes)
	}
	destination.NodeID = "automatic-second"
	if !crossSpaceFlowTargetAllowed(destination, []CrossSpaceFlowWorkflow{external}) {
		t.Fatal("legacy external automatic node was removed from completion targets")
	}
	sources := []CrossSpaceFlowWorkflow{projectCrossSpaceFlowWorkflow(workflow, false)}
	observed := CrossSpaceFlowSource{WorkflowID: workflow.ID, Kind: CrossSpaceFlowNodeCompleted, NodeID: node.ID}
	if crossSpaceFlowRuleSourceAllowed(CrossSpaceFlowRule{Source: observed}, sources) ||
		!crossSpaceFlowRuleSourceAllowed(CrossSpaceFlowRule{Source: observed, Mode: CrossSpaceFlowPrerequisite}, sources) {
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
			requireWorkflowMigrationNodeError(t, normalizeProjectDefinition(&draft), test.code)
			location, err := validateProjectNodeFlowGraph(draft.Workflows[0], TemplatePublicationLocation{Section: "workflows", ID: workflow.ID})
			requireWorkflowMigrationNodeError(t, err, test.code)
			if location.ItemID != modified.ID {
				t.Fatalf("publication issue did not identify the node: %+v", location)
			}
		})
	}
}

func TestAutomaticNodeRejectsManualSimulationAndMigrationConfirmation(t *testing.T) {
	automatic := workflowMigrationTestFlow("start")
	automatic.NodeFlow.Nodes[0].Completion, automatic.NodeFlow.Nodes[0].RoleIDs = automaticNodeCompletion, nil
	if options := workflowMigrationNodeOptions(&automatic); len(options) != 1 || !options[0].Automatic {
		t.Fatalf("workflow migration options do not identify the automatic node: %+v", options)
	}
	opened := recordNodeState{Attempts: []RecordNodeAttempt{{NodeID: "start", Attempt: 1, State: nodeActive}}}
	err := templateSimulationNodeStep(&Record{}, automatic, nil, &opened, TemplateSimulationStep{NodeID: "start", Action: "confirm"}, nil, templateSimulationDeliverables{})
	requireWorkflowMigrationNodeError(t, err, "node_automatic_completion_required")
	_, _, err = planRecordWorkflowMigrationNodes(nil, recordNodeState{}, automatic, nil, nil, []string{"start"}, workflowMigrationTestTime)
	requireWorkflowMigrationNodeError(t, err, "node_automatic_completion_required")

	finishedAt := workflowMigrationTestTime.Add(-time.Hour)
	finished := recordNodeState{Attempts: []RecordNodeAttempt{{NodeID: "start", Attempt: 1, State: nodeCompleted, ClosedAt: &finishedAt}}}
	synthesized := recordNodeState{Attempts: []RecordNodeAttempt{{NodeID: "start", Attempt: 1, State: nodeCompleted, ClosedAt: &finishedAt,
		MigrationDisposition: migratedNodeComplete}}}
	manual := workflowMigrationTestFlow("start")
	for _, test := range []struct {
		name        string
		previous    recordFlowSnapshot
		state       recordNodeState
		want        string
		disposition string
	}{
		{"actual automatic completion", automatic, finished, nodeCompleted, migratedNodeCarried},
		{"manual completion cannot carry into automatic", manual, finished, nodeActive, migratedNodeRestarted},
		{"active automatic remains active", automatic, opened, nodeActive, migratedNodeRestarted},
		{"synthetic automatic confirmation cannot carry", automatic, synthesized, nodeActive, migratedNodeRestarted},
	} {
		t.Run(test.name, func(t *testing.T) {
			next, _, err := planRecordWorkflowMigrationNodes(&test.previous, test.state, automatic, nil, nil, nil, workflowMigrationTestTime)
			if err != nil {
				t.Fatal(err)
			}
			attempt := next.Attempts[next.currentAttempts()["start"]]
			if attempt.State != test.want || attempt.MigrationDisposition != test.disposition || len(attempt.Votes) != 0 {
				t.Fatalf("incorrect automatic migration state: %+v", attempt)
			}
		})
	}
}
