package store

import (
	"encoding/json"
	"slices"
	"testing"
)

func milestoneSpaceWorkflow() SpaceWorkflow {
	return SpaceWorkflow{ID: "delivery", Name: "Delivery", InitialStatusID: "todo",
		Statuses: []WorkflowStatus{{ID: "todo", Category: "todo"}, {ID: "active", Category: "in_progress"}, {ID: "done", Category: "done"}},
		NodeFlow: &SpaceNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []SpaceWorkflowNode{
				{ID: "prepare", Name: "Prepare", Completion: "any", RoleIDs: []string{"owner"}},
				{ID: "review", Name: "Review", Completion: "all", Milestone: true, RoleIDs: []string{"owner"}},
				{ID: "ship", Name: "Ship", Completion: "any", RoleIDs: []string{"owner"}},
			},
			Edges: []SpaceNodeEdge{{From: "prepare", To: "review"}, {From: "review", To: "ship"}},
		}}
}

func TestSpaceNodeMilestoneDraftAndPublication(t *testing.T) {
	duration := 1
	for _, tc := range []struct {
		name, completion, mode string
		duration               *int
		code                   string
	}{
		{name: "human confirms", completion: "any"},
		{name: "all humans confirm", completion: "all", mode: NodeScheduleModeNodeTotal},
		{name: "automatic", completion: automaticNodeCompletion, code: "invalid_space_node_milestone"},
		{name: "personal", completion: "any", mode: NodeScheduleModePerPerson, code: "invalid_space_node_milestone"},
		{name: "dynamic", completion: "any", mode: NodeScheduleModeDynamic, code: "invalid_space_node_milestone"},
		{name: "base duration", completion: "any", duration: &duration, code: "invalid_space_node_milestone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workflow := milestoneSpaceWorkflow()
			node := &workflow.NodeFlow.Nodes[1]
			node.Completion, node.DefaultScheduleMode, node.BaseDurationWorkdays = tc.completion, tc.mode, tc.duration
			assertNodeAssigneeModeError(t, normalizeSpaceNodeFlowDraft(workflow.NodeFlow), tc.code)
			location, err := validateSpaceNodeFlowGraph(workflow, TemplatePublicationLocation{})
			assertNodeAssigneeModeError(t, err, tc.code)
			if err != nil && location.ItemID != node.ID {
				t.Fatalf("expected milestone diagnostic at %s, got %+v", node.ID, location)
			}
		})
	}
}

func TestSpaceNodeMilestoneScheduleRulePublication(t *testing.T) {
	for _, tc := range []struct {
		name, sourceDate, targetDate, code string
		outgoing, cross                    bool
	}{
		{name: "local incoming finish", sourceDate: "start", targetDate: "finish"},
		{name: "local outgoing finish", outgoing: true, sourceDate: "finish", targetDate: "start"},
		{name: "local incoming start", sourceDate: "finish", targetDate: "start", code: "invalid_space_node_schedule_rule"},
		{name: "local outgoing start", outgoing: true, sourceDate: "start", targetDate: "finish", code: "invalid_space_node_schedule_rule"},
		{name: "peer incoming finish", cross: true, sourceDate: "start", targetDate: "finish"},
		{name: "peer outgoing finish", cross: true, outgoing: true, sourceDate: "finish", targetDate: "start"},
		{name: "peer incoming start", cross: true, sourceDate: "finish", targetDate: "start", code: invalidSpaceCrossProjectDateRulePreset},
		{name: "peer outgoing start", cross: true, outgoing: true, sourceDate: "start", targetDate: "finish", code: invalidSpaceCrossProjectDateRulePreset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workflow := milestoneSpaceWorkflow()
			if tc.cross {
				direction := spaceCrossProjectDateRulePeerToLocal
				if tc.outgoing {
					direction = spaceCrossProjectDateRuleLocalToPeer
				}
				workflow.NodeFlow.CrossProjectDateRulePresets = []SpaceCrossProjectDateRulePreset{{ID: "bound", PeerKey: "partner", NodeID: "review",
					Direction: direction, SourceDate: tc.sourceDate, TargetDate: tc.targetDate}}
			} else {
				source, target := "prepare", "review"
				if tc.outgoing {
					source, target = "review", "ship"
				}
				workflow.NodeFlow.ScheduleRules = []SpaceNodeScheduleRule{{SourceNodeID: source, TargetNodeID: target,
					SourceDate: tc.sourceDate, TargetDate: tc.targetDate}}
			}
			if err := normalizeSpaceNodeFlowDraft(workflow.NodeFlow); err != nil {
				t.Fatalf("the draft should retain a rule the user can repair: %v", err)
			}
			_, err := validateSpaceNodeFlowGraph(workflow, TemplatePublicationLocation{})
			assertNodeAssigneeModeError(t, err, tc.code)
		})
	}
}

func TestSpaceNodeMilestoneSurvivesImportAndPinning(t *testing.T) {
	workflow := milestoneSpaceWorkflow()
	workflow.NodeFlow.Nodes[1].ResourceID = "review-resource"
	imported := workflow
	imported.NodeFlow = rewriteSpaceImportNodeFlow(*workflow.NodeFlow, func(_, id string) string {
		if id == "review-resource" {
			return "local-resource"
		}
		return id
	}, slices.Clone[[]string])
	config := SpaceConfiguration{Workflows: []SpaceWorkflow{imported},
		NodeResources: []SpaceNodeResource{{ID: "local-resource", Completion: "any", RoleIDs: []string{"owner"}}}}
	resolveSpaceNodeResources(&config)
	if err := normalizeSpaceNodeFlowDraft(imported.NodeFlow); err != nil {
		t.Fatal(err)
	}
	pinned, err := buildRecordFlow(config, SpaceType{WorkflowIDs: []string{imported.ID}}, imported.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(pinned)
	if err != nil {
		t.Fatal(err)
	}
	var stored recordFlowSnapshot
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	node := stored.NodeFlow.Nodes[1]
	if !node.Milestone || node.ResourceID != "" || node.Completion != "any" || workflow.NodeFlow.Nodes[1].ResourceID != "review-resource" {
		t.Fatalf("incorrect pinned node or modified import source: %+v, %+v", node, workflow.NodeFlow.Nodes[1])
	}
	ordinary, err := json.Marshal(stored.NodeFlow.Nodes[0])
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(ordinary, &wire); err != nil {
		t.Fatal(err)
	}
	if _, found := wire["milestone"]; found {
		t.Fatal("the ordinary node changed its existing JSON shape")
	}

	duration := 2
	config.NodeResources[0].BaseDurationWorkdays = &duration
	resolveSpaceNodeResources(&config)
	assertNodeAssigneeModeError(t, normalizeSpaceNodeFlowDraft(imported.NodeFlow), "invalid_space_node_milestone")
}
