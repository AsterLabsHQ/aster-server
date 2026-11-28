package store

import "testing"

func TestSpaceNodeUnscheduledTrackingDraftAndPublication(t *testing.T) {
	const invalidTracking = "invalid_space_node_unscheduled_tracking"
	for _, scenario := range []struct {
		name, completion, code string
		milestone              bool
	}{
		{name: "manual", completion: "any"},
		{name: "milestone", completion: "all", milestone: true, code: invalidTracking},
		{name: "automatic", completion: automaticNodeCompletion, code: invalidTracking},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			workflow := milestoneSpaceWorkflow()
			node := &workflow.NodeFlow.Nodes[1]
			node.Completion, node.Milestone = scenario.completion, scenario.milestone
			node.TrackUnscheduled = true
			assertNodeAssigneeModeError(t, normalizeSpaceNodeFlowDraft(workflow.NodeFlow), scenario.code)
			location, err := validateSpaceNodeFlowGraph(workflow, TemplatePublicationLocation{})
			assertNodeAssigneeModeError(t, err, scenario.code)
			if err != nil && location.ItemID != node.ID {
				t.Fatalf("expected tracking diagnostic for %q, got %+v", node.ID, location)
			}
		})
	}
}
