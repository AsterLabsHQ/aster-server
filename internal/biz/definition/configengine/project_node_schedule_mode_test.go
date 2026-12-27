package configengine

import (
	"encoding/json"
	"strconv"
	"testing"
)

func TestProjectNodeDefaultScheduleMode(t *testing.T) {
	for _, scenario := range []struct {
		name, mode, completion, assigneeMode, draftError, publishError string
		roles                                                          []string
	}{
		{name: "default node total", roles: []string{"owner"}},
		{name: "explicit node total", mode: NodeScheduleModeNodeTotal, roles: []string{"owner"}},
		{name: "automatic with node total", mode: NodeScheduleModeNodeTotal, completion: automaticNodeCompletion},
		{name: "role linked", mode: NodeScheduleModePerPerson, roles: []string{"owner"}},
		{name: "direct", mode: NodeScheduleModePerPerson, assigneeMode: NodeAssigneeModeDirect},
		{name: "role scope", mode: NodeScheduleModePerPerson, assigneeMode: NodeAssigneeModeRoleScope, roles: []string{"owner"}},
		{name: "dynamic role linked", mode: NodeScheduleModeDynamic, roles: []string{"owner"}},
		{name: "dynamic direct", mode: NodeScheduleModeDynamic, assigneeMode: NodeAssigneeModeDirect},
		{name: "dynamic role scope", mode: NodeScheduleModeDynamic, assigneeMode: NodeAssigneeModeRoleScope, roles: []string{"owner"}},
		{name: "draft with role still to configure", mode: NodeScheduleModePerPerson, publishError: "invalid_project_node_role"},
		{name: "automatic with personal plans", mode: NodeScheduleModePerPerson, completion: automaticNodeCompletion,
			draftError: "invalid_project_node_schedule_mode", publishError: "invalid_project_node_schedule_mode"},
		{name: "automatic with dynamic plans", mode: NodeScheduleModeDynamic, completion: automaticNodeCompletion,
			draftError: "invalid_project_node_schedule_mode", publishError: "invalid_project_node_schedule_mode"},
		{name: "unknown mode", mode: "unknown", roles: []string{"owner"},
			draftError: "invalid_project_node_schedule_mode", publishError: "invalid_project_node_schedule_mode"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			flow := &ProjectNodeFlow{StartNodeID: "check", InProgressStatusID: "doing", CompletedStatusID: "done", Nodes: []ProjectWorkflowNode{{
				ID: "check", Name: "Check", Completion: scenario.completion, AssigneeMode: scenario.assigneeMode,
				DefaultScheduleMode: scenario.mode, RoleIDs: scenario.roles,
			}}}
			assertNodeAssigneeModeError(t, normalizeProjectNodeFlowDraft(flow), scenario.draftError)
			location, err := validateProjectNodeFlowGraph(ProjectWorkflow{InitialStatusID: "todo", NodeFlow: flow,
				Statuses: []WorkflowStatus{{ID: "todo", Category: "todo"}, {ID: "doing", Category: "in_progress"}, {ID: "done", Category: "done"}},
			}, TemplatePublicationLocation{})
			assertNodeAssigneeModeError(t, err, scenario.publishError)
			if err != nil && location.ItemID != "check" {
				t.Fatalf("publication error did not identify the node: %+v", location)
			}
			if scenario.draftError != "" {
				return
			}
			node := flow.Nodes[0]
			want := scenario.mode
			if want == "" {
				want = NodeScheduleModeNodeTotal
			}
			if got := node.DefaultScheduleMode; got != want {
				t.Fatalf("defaultScheduleMode = %s, want %s", got, want)
			}
			encodedMode := strconv.Quote(want)
			raw, err := json.Marshal(node)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if value := string(wire["defaultScheduleMode"]); value != encodedMode {
				t.Fatalf("serialized mode = %q for effective mode %s, want %q", value, want, encodedMode)
			}
		})
	}
}

func TestProjectNodeDefaultScheduleModeSurvivesImportAndPinning(t *testing.T) {
	for _, mode := range []string{NodeScheduleModeNodeTotal, NodeScheduleModePerPerson, NodeScheduleModeDynamic} {
		t.Run(mode, func(t *testing.T) {
			testProjectNodeDefaultScheduleModeSurvivesImportAndPinning(t, mode)
		})
	}
}

func testProjectNodeDefaultScheduleModeSurvivesImportAndPinning(t *testing.T, mode string) {
	t.Helper()
	workflow := ProjectWorkflow{ID: "review-flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{
		ID: "review", Name: "Review", ResourceID: "review-resource", DefaultScheduleMode: mode,
	}}}}
	resource := ProjectTemplateImportReference{Kind: projectDefinitionNodeResource, ID: "review-resource"}
	component := projectImportComponent{Ref: ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: workflow.ID}, Definition: workflow}
	imported := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{resource: "local-resource"}, "local-flow", "Local flow").Definition.(ProjectWorkflow)
	config := ProjectDefinition{
		Workflows:     []ProjectWorkflow{imported},
		NodeResources: []ProjectNodeResource{{ID: "local-resource", Completion: "all", RoleIDs: []string{"owner"}}},
	}
	resolveProjectNodeResources(&config)
	if err := normalizeProjectNodeFlowDraft(imported.NodeFlow); err != nil {
		t.Fatal(err)
	}
	kind := ProjectWorkItemType{WorkflowIDs: []string{imported.ID}}
	pinned, err := buildRecordFlow(config, kind, imported.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(pinned)
	if err != nil {
		t.Fatal(err)
	}
	imported.NodeFlow.Nodes[0].DefaultScheduleMode = ""
	var stored recordFlowSnapshot
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	node := stored.NodeFlow.Nodes[0]
	if node.DefaultScheduleMode != mode || node.AssigneeMode != NodeAssigneeModeRoleLinked || node.ResourceID != "" || node.Completion != "all" ||
		len(node.RoleIDs) != 1 || node.RoleIDs[0] != "owner" || workflow.NodeFlow.Nodes[0].ResourceID != resource.ID ||
		workflow.NodeFlow.Nodes[0].DefaultScheduleMode != mode {
		t.Fatalf("incorrect pinned node or overwritten import source: %+v, %+v", node, workflow.NodeFlow.Nodes[0])
	}
}
