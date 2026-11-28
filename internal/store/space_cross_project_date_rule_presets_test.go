package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestSpaceCrossProjectDateRulePresetDraftShape(t *testing.T) {
	first := SpaceCrossProjectDateRulePreset{ID: "a", PeerKey: "partner", NodeID: "unresolved",
		Direction: spaceCrossProjectDateRulePeerToLocal, SourceDate: "finish", TargetDate: "start", OffsetWorkdays: -366}
	second := first
	second.ID, second.TargetDate, second.OffsetWorkdays = "b", "finish", 366
	draft := []SpaceCrossProjectDateRulePreset{second, first}
	flow := SpaceNodeFlow{CrossProjectDateRulePresets: draft}
	if err := normalizeSpaceNodeFlowDraft(&flow); err != nil || !slices.Equal(flow.CrossProjectDateRulePresets, []SpaceCrossProjectDateRulePreset{first, second}) ||
		!slices.Equal(draft, []SpaceCrossProjectDateRulePreset{second, first}) {
		t.Fatalf("expected sorted independent draft copy with unresolved node allowed: %+v / %v", flow.CrossProjectDateRulePresets, err)
	}
	wrongDirection, wrongDate, wrongOffset, duplicateID, duplicateRule := first, first, first, second, first
	wrongDirection.Direction = "either"
	wrongDate.SourceDate = "date"
	wrongOffset.OffsetWorkdays = -367
	duplicateID.ID = first.ID
	duplicateRule.ID, duplicateRule.OffsetWorkdays = "duplicate", 0
	tooManyPeers := make([]SpaceCrossProjectDateRulePreset, maxSpaceCrossProjectDateRulePeers+1)
	for i := range tooManyPeers {
		preset := first
		preset.ID, preset.PeerKey = fmt.Sprintf("rule-%d", i), fmt.Sprintf("peer-%d", i)
		tooManyPeers[i] = preset
	}
	for _, presets := range [][]SpaceCrossProjectDateRulePreset{
		{wrongDirection}, {wrongDate}, {wrongOffset}, {first, duplicateID}, {first, duplicateRule}, tooManyPeers,
		make([]SpaceCrossProjectDateRulePreset, maxSpaceCrossProjectDateRulePresets+1),
	} {
		var problem *Error
		err := normalizeSpaceNodeFlowDraft(&SpaceNodeFlow{CrossProjectDateRulePresets: presets})
		if !errors.As(err, &problem) || problem.Code != invalidSpaceCrossProjectDateRulePreset {
			t.Fatalf("invalid preset draft accepted: %+v / %v", presets, err)
		}
	}
}

func TestSpaceCrossProjectDateRulePresetPublication(t *testing.T) {
	peerToLocal := func(node, key string) SpaceCrossProjectDateRulePreset {
		return SpaceCrossProjectDateRulePreset{ID: "a", PeerKey: key, NodeID: node, Direction: spaceCrossProjectDateRulePeerToLocal, SourceDate: "finish", TargetDate: "start"}
	}
	localToPeer := func(node, key string) SpaceCrossProjectDateRulePreset {
		return SpaceCrossProjectDateRulePreset{ID: "b", PeerKey: key, NodeID: node, Direction: spaceCrossProjectDateRuleLocalToPeer, SourceDate: "finish", TargetDate: "start"}
	}
	const cycle = "space_cross_project_date_rule_preset_cycle"
	localRule := SpaceNodeScheduleRule{SourceNodeID: "review", TargetNodeID: "parallel", SourceDate: "finish", TargetDate: "start"}
	for _, tc := range []struct {
		name, code, node string
		presets          []SpaceCrossProjectDateRulePreset
		localRules       []SpaceNodeScheduleRule
	}{
		{name: "different peers remain portable", presets: []SpaceCrossProjectDateRulePreset{peerToLocal("start", "a"), localToPeer("review", "b")}},
		{name: "unknown node", code: invalidSpaceCrossProjectDateRulePreset, node: "missing", presets: []SpaceCrossProjectDateRulePreset{peerToLocal("missing", "a")}},
		{name: "native flow cycle", code: cycle, node: "review", presets: []SpaceCrossProjectDateRulePreset{peerToLocal("start", "partner"), localToPeer("review", "partner")}},
		{name: "local date rule cycle", code: cycle, node: "parallel", presets: []SpaceCrossProjectDateRulePreset{peerToLocal("review", "partner"), localToPeer("parallel", "partner")}, localRules: []SpaceNodeScheduleRule{localRule}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := &SpaceNodeFlow{StartNodeID: "start", InProgressStatusID: "active", CompletedStatusID: "done",
				CrossProjectDateRulePresets: tc.presets, ScheduleRules: tc.localRules,
				Edges: []SpaceNodeEdge{{From: "start", To: "review"}, {From: "start", To: "parallel"}},
			}
			for _, node := range []string{"start", "review", "parallel"} {
				flow.Nodes = append(flow.Nodes, SpaceWorkflowNode{ID: node, Name: node, RoleIDs: []string{"owner"}})
			}
			if err := normalizeSpaceNodeFlowDraft(flow); err != nil {
				t.Fatalf("publication-only issue blocked draft: %v", err)
			}
			workflow := SpaceWorkflow{ID: "delivery", Name: "交付", InitialStatusID: "todo", NodeFlow: flow,
				Statuses: []WorkflowStatus{{ID: "todo", Category: "todo"}, {ID: "active", Category: "in_progress"}, {ID: "done", Category: "done"}},
			}
			location := TemplatePublicationLocation{Section: "workflows", ID: workflow.ID}
			at, err := validateSpaceNodeFlowGraph(workflow, location)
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

func TestSpaceCrossProjectDateRulePresetsSurviveTemplateAndPinnedFlow(t *testing.T) {
	preset := SpaceCrossProjectDateRulePreset{ID: "review", PeerKey: "supplier", NodeID: "review",
		Direction: spaceCrossProjectDateRulePeerToLocal, SourceDate: "start", TargetDate: "finish", OffsetWorkdays: 2}
	flow := &SpaceNodeFlow{Nodes: []SpaceWorkflowNode{{ID: "review", ResourceID: "review-resource"}}, CrossProjectDateRulePresets: []SpaceCrossProjectDateRulePreset{preset}}
	imported := rewriteSpaceImportNodeFlow(*flow, func(_, id string) string { return "imported-" + id }, slices.Clone[[]string])
	if imported.CrossProjectDateRulePresets[0] != preset {
		t.Fatalf("import changed a portable preset: %+v", imported.CrossProjectDateRulePresets)
	}
	imported.CrossProjectDateRulePresets[0].OffsetWorkdays++
	if flow.CrossProjectDateRulePresets[0] != preset {
		t.Fatal("import shared a mutable preset slice with its source")
	}
	definition := SpaceConfiguration{Workflows: []SpaceWorkflow{{ID: "delivery", NodeFlow: flow}}}
	contents := projectTemplateContents{release: &SpaceRelease{Configuration: definition}, independent: true}
	templateBody, err := contents.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := decodeProjectTemplateSnapshot(t.Context(), nil, "tenant", "space", 0, templateBody)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := buildRecordFlow(loaded.release.Configuration, SpaceType{WorkflowIDs: []string{"delivery"}}, "delivery", nil)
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
	if !slices.Equal(restored.NodeFlow.CrossProjectDateRulePresets, []SpaceCrossProjectDateRulePreset{preset}) || restored.NodeFlow.Nodes[0].ResourceID != "" {
		t.Fatalf("pinned flow missed its portable preset or leaked a resource ID: %+v", restored.NodeFlow)
	}
}
