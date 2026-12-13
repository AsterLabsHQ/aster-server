package configengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestProjectCrossProjectDateRulePresetDraftShape(t *testing.T) {
	first := ProjectCrossProjectDateRulePreset{ID: "a", PeerKey: "partner", NodeID: "unresolved",
		Direction: projectCrossProjectDateRulePeerToLocal, SourceDate: "finish", TargetDate: "start", OffsetWorkdays: -366}
	second := first
	second.ID, second.TargetDate, second.OffsetWorkdays = "b", "finish", 366
	draft := []ProjectCrossProjectDateRulePreset{second, first}
	flow := ProjectNodeFlow{CrossProjectDateRulePresets: draft}
	if err := normalizeProjectNodeFlowDraft(&flow); err != nil || !slices.Equal(flow.CrossProjectDateRulePresets, []ProjectCrossProjectDateRulePreset{first, second}) ||
		!slices.Equal(draft, []ProjectCrossProjectDateRulePreset{second, first}) {
		t.Fatalf("expected sorted independent draft copy with unresolved node allowed: %+v / %v", flow.CrossProjectDateRulePresets, err)
	}
	wrongDirection, wrongDate, wrongOffset, duplicateID, duplicateRule := first, first, first, second, first
	wrongDirection.Direction = "either"
	wrongDate.SourceDate = "date"
	wrongOffset.OffsetWorkdays = -367
	duplicateID.ID = first.ID
	duplicateRule.ID, duplicateRule.OffsetWorkdays = "duplicate", 0
	tooManyPeers := make([]ProjectCrossProjectDateRulePreset, maxProjectCrossProjectDateRulePeers+1)
	for i := range tooManyPeers {
		preset := first
		preset.ID, preset.PeerKey = fmt.Sprintf("rule-%d", i), fmt.Sprintf("peer-%d", i)
		tooManyPeers[i] = preset
	}
	for _, presets := range [][]ProjectCrossProjectDateRulePreset{
		{wrongDirection}, {wrongDate}, {wrongOffset}, {first, duplicateID}, {first, duplicateRule}, tooManyPeers,
		make([]ProjectCrossProjectDateRulePreset, maxProjectCrossProjectDateRulePresets+1),
	} {
		var problem *Error
		err := normalizeProjectNodeFlowDraft(&ProjectNodeFlow{CrossProjectDateRulePresets: presets})
		if !errors.As(err, &problem) || problem.Code != invalidProjectCrossProjectDateRulePreset {
			t.Fatalf("invalid preset draft accepted: %+v / %v", presets, err)
		}
	}
}

func TestProjectCrossProjectDateRulePresetPublication(t *testing.T) {
	peerToLocal := func(node, key string) ProjectCrossProjectDateRulePreset {
		return ProjectCrossProjectDateRulePreset{ID: "a", PeerKey: key, NodeID: node, Direction: projectCrossProjectDateRulePeerToLocal, SourceDate: "finish", TargetDate: "start"}
	}
	localToPeer := func(node, key string) ProjectCrossProjectDateRulePreset {
		return ProjectCrossProjectDateRulePreset{ID: "b", PeerKey: key, NodeID: node, Direction: projectCrossProjectDateRuleLocalToPeer, SourceDate: "finish", TargetDate: "start"}
	}
	const cycle = "project_cross_project_date_rule_preset_cycle"
	localRule := ProjectNodeScheduleRule{SourceNodeID: "review", TargetNodeID: "parallel", SourceDate: "finish", TargetDate: "start"}
	for _, tc := range []struct {
		name, code, node string
		presets          []ProjectCrossProjectDateRulePreset
		localRules       []ProjectNodeScheduleRule
	}{
		{name: "different peers remain portable", presets: []ProjectCrossProjectDateRulePreset{peerToLocal("start", "a"), localToPeer("review", "b")}},
		{name: "unknown node", code: invalidProjectCrossProjectDateRulePreset, node: "missing", presets: []ProjectCrossProjectDateRulePreset{peerToLocal("missing", "a")}},
		{name: "native flow cycle", code: cycle, node: "review", presets: []ProjectCrossProjectDateRulePreset{peerToLocal("start", "partner"), localToPeer("review", "partner")}},
		{name: "local date rule cycle", code: cycle, node: "parallel", presets: []ProjectCrossProjectDateRulePreset{peerToLocal("review", "partner"), localToPeer("parallel", "partner")}, localRules: []ProjectNodeScheduleRule{localRule}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := &ProjectNodeFlow{StartNodeID: "start", InProgressStatusID: "active", CompletedStatusID: "done",
				CrossProjectDateRulePresets: tc.presets, ScheduleRules: tc.localRules,
				Edges: []ProjectNodeEdge{{From: "start", To: "review"}, {From: "start", To: "parallel"}},
			}
			for _, node := range []string{"start", "review", "parallel"} {
				flow.Nodes = append(flow.Nodes, ProjectWorkflowNode{ID: node, Name: node, RoleIDs: []string{"owner"}})
			}
			if err := normalizeProjectNodeFlowDraft(flow); err != nil {
				t.Fatalf("publication-only issue blocked draft: %v", err)
			}
			workflow := ProjectWorkflow{ID: "delivery", Name: "交付", InitialStatusID: "todo", NodeFlow: flow,
				Statuses: []WorkflowStatus{{ID: "todo", Category: "todo"}, {ID: "active", Category: "in_progress"}, {ID: "done", Category: "done"}},
			}
			location := TemplatePublicationLocation{Section: "workflows", ID: workflow.ID}
			at, err := validateProjectNodeFlowGraph(workflow, location)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("valid portable presets blocked: %v", err)
				}
				return
			}
			var issue *Error
			if !errors.As(err, &issue) || issue.Code != tc.code || at.Section != "workflows" || at.ID != workflow.ID || at.ItemID != tc.node {
				t.Fatalf("expected %s at %s, got %v at %+v", tc.code, tc.node, err, at)
			}
		})
	}
}

func TestProjectCrossProjectDateRulePresetsSurviveTemplateAndPinnedFlow(t *testing.T) {
	preset := ProjectCrossProjectDateRulePreset{ID: "review", PeerKey: "supplier", NodeID: "review",
		Direction: projectCrossProjectDateRulePeerToLocal, SourceDate: "start", TargetDate: "finish", OffsetWorkdays: 2}
	flow := &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: "review", ResourceID: "review-resource"}}, CrossProjectDateRulePresets: []ProjectCrossProjectDateRulePreset{preset}}
	imported := rewriteProjectImportNodeFlow(*flow, func(_, id string) string { return "imported-" + id }, slices.Clone[[]string])
	if imported.CrossProjectDateRulePresets[0] != preset {
		t.Fatalf("import changed a portable preset: %+v", imported.CrossProjectDateRulePresets)
	}
	imported.CrossProjectDateRulePresets[0].OffsetWorkdays++
	if flow.CrossProjectDateRulePresets[0] != preset {
		t.Fatal("import shared a mutable preset slice with its source")
	}
	definition := ProjectDefinition{Workflows: []ProjectWorkflow{{ID: "delivery", NodeFlow: flow}}}
	contents := projectTemplateContents{definition: definition}
	templateBody, err := contents.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := decodeProjectTemplateSnapshot(templateBody)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := buildRecordFlow(loaded.definition, ProjectWorkItemType{WorkflowIDs: []string{"delivery"}}, "delivery", nil)
	if err != nil {
		t.Fatal(err)
	}
	pinnedBody, err := json.Marshal(pinned)
	if err != nil {
		t.Fatal(err)
	}
	flow.CrossProjectDateRulePresets[0].OffsetWorkdays++
	var restored recordFlowSnapshot
	if err := json.Unmarshal(pinnedBody, &restored); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(restored.NodeFlow.CrossProjectDateRulePresets, []ProjectCrossProjectDateRulePreset{preset}) || restored.NodeFlow.Nodes[0].ResourceID != "" {
		t.Fatalf("pinned flow missed its portable preset or leaked a resource ID: %+v", restored.NodeFlow)
	}
}
