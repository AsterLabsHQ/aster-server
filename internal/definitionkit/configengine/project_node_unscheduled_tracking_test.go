package configengine

import "testing"

func TestProjectNodeUnscheduledTrackingDraftAndPublication(t *testing.T) {
	const invalidTracking = "invalid_project_node_unscheduled_tracking"
	for _, scenario := range []struct {
		name, completion, code string
		milestone              bool
	}{
		{name: "manual", completion: "any"},
		{name: "milestone", completion: "all", milestone: true, code: invalidTracking},
		{name: "automatic", completion: automaticNodeCompletion, code: invalidTracking},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			workflow := milestoneProjectWorkflow()
			node := &workflow.NodeFlow.Nodes[1]
			node.Completion, node.Milestone = scenario.completion, scenario.milestone
			node.TrackUnscheduled = true
			assertNodeAssigneeModeError(t, normalizeProjectNodeFlowDraft(workflow.NodeFlow), scenario.code)
			location, err := validateProjectNodeFlowGraph(workflow, TemplatePublicationLocation{})
			assertNodeAssigneeModeError(t, err, scenario.code)
			if err != nil && location.ItemID != node.ID {
				t.Fatalf("expected tracking diagnostic for %q, got %+v", node.ID, location)
			}
		})
	}
}
