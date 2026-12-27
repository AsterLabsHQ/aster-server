package configengine

import (
	"encoding/json"
	"testing"
	"time"
)

func TestProjectNodeElementRulesUseResolvedAndEligibleCounts(t *testing.T) {
	percent, quorum := 100, 2
	conclusion := ProjectNodeConclusion{FallbackOptionID: "fallback", Rules: []ProjectNodeConclusionRule{
		{OptionID: "veto", Source: NodeConclusionRuleSourceElements, Comparison: NodeConclusionVeto,
			WhenOptionIDs: []string{NodeConclusionFailed}, RequiredElementsOnly: true, Quorum: &quorum},
		{OptionID: "all", Source: NodeConclusionRuleSourceElements, Comparison: NodeConclusionUnanimous,
			WhenOptionIDs: []string{NodeConclusionPassed}},
		{OptionID: "ratio", Source: NodeConclusionRuleSourceElements, Comparison: NodeConclusionAtLeast,
			WhenOptionIDs: []string{NodeConclusionPassed}, Percent: &percent},
	}}
	for _, test := range []struct {
		name               string
		required, optional []string
		want               string
	}{
		{name: "empty is never unanimous", want: "fallback"},
		{name: "entirely unresolved is never unanimous", required: []string{"", ""}, want: "fallback"},
		{name: "unresolved omitted from ratio but blocks unanimity", required: []string{NodeConclusionPassed, ""}, want: "ratio"},
		{name: "first matching rule wins", required: []string{NodeConclusionPassed}, optional: []string{NodeConclusionPassed}, want: "all"},
		{name: "quorum does not count unresolved or optional", required: []string{NodeConclusionFailed, ""}, optional: []string{NodeConclusionPassed}, want: "fallback"},
		{name: "optional rejection cannot veto required elements", required: []string{NodeConclusionPassed, NodeConclusionPassed}, optional: []string{NodeConclusionFailed}, want: "fallback"},
		{name: "a failed required result wins", required: []string{NodeConclusionFailed, NodeConclusionNeutral}, want: "veto"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var evidence recordNodeConclusionEvidence
			for _, outcome := range test.required {
				evidence.AddElementOutcome(outcome, true)
			}
			for _, outcome := range test.optional {
				evidence.AddElementOutcome(outcome, false)
			}
			if got := evaluateProjectNodeConclusion(conclusion, []string{"go"}, evidence); got != test.want {
				t.Fatalf("node conclusion = %q, want %q", got, test.want)
			}
		})
	}
}

func TestProjectNodeConclusionAdvancedRulesRunWithOneOwner(t *testing.T) {
	quorum := 2
	percent := 50
	for _, test := range []struct {
		name       string
		rule       ProjectNodeConclusionRule
		personal   string
		wantOption string
	}{
		{name: "personal veto", rule: ProjectNodeConclusionRule{OptionID: "nogo", WhenOptionIDs: []string{"risk"}, Comparison: NodeConclusionVeto},
			personal: "risk", wantOption: "nogo"},
		{name: "personal unanimous", rule: ProjectNodeConclusionRule{OptionID: "nogo", WhenOptionIDs: []string{"risk"}, Comparison: NodeConclusionUnanimous},
			personal: "risk", wantOption: "nogo"},
		{name: "personal quorum", rule: ProjectNodeConclusionRule{OptionID: "nogo", WhenOptionIDs: []string{"nogo"}, Comparison: NodeConclusionMoreThan,
			Percent: &percent, Quorum: &quorum}, personal: "nogo", wantOption: "go"},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := reviewConclusion()
			config.Rules = []ProjectNodeConclusionRule{test.rule}
			if err := normalizeProjectNodeConclusion(config, "all"); err != nil {
				t.Fatal(err)
			}
			node := ProjectWorkflowNode{ID: "review", Completion: "all", Conclusion: config}
			conclusion, err := decideRecordNodeConclusion(node, reviewNodeAttempt(), map[string]bool{"ana": true}, "ana",
				RecordNodeActionInput{ConclusionID: test.personal}, false, time.Time{}, recordNodeConclusionEvidence{})
			if err != nil || conclusion.OptionID != test.wantOption || conclusion.Source != NodeConclusionSourceRule {
				t.Fatalf("expected a rule conclusion %q, got %+v (%v)", test.wantOption, conclusion, err)
			}
		})
	}
}

func TestProjectNodeConclusionRuleValidationAndEffectiveBindings(t *testing.T) {
	withoutPercent := func(rule *ProjectNodeConclusionRule) { rule.Percent = nil }
	for name, mutate := range map[string]func(*ProjectNodeConclusionRule){
		"ratio requires percent": withoutPercent,
		"veto forbids percent": func(rule *ProjectNodeConclusionRule) {
			rule.Comparison = NodeConclusionVeto
		},
		"unanimous forbids percent": func(rule *ProjectNodeConclusionRule) {
			rule.Comparison = NodeConclusionUnanimous
		},
		"no zero quorum": func(rule *ProjectNodeConclusionRule) {
			zero := 0
			rule.Quorum = &zero
		},
		"invalid result vocabulary": func(rule *ProjectNodeConclusionRule) {
			rule.Source = NodeConclusionRuleSourceElements
		},
		"required filter demands element source": func(rule *ProjectNodeConclusionRule) {
			rule.RequiredElementsOnly = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			config := reviewConclusion()
			mutate(&config.Rules[0])
			requireStoreErrorCode(t, normalizeProjectNodeConclusion(config, "all"), "invalid_project_node_conclusion")
		})
	}
	config := reviewConclusion()
	config.Rules = []ProjectNodeConclusionRule{{OptionID: "nogo", Comparison: NodeConclusionVeto, Source: NodeConclusionRuleSourceElements,
		WhenOptionIDs: []string{NodeConclusionFailed}, RequiredElementsOnly: true}}
	node := ProjectWorkflowNode{ID: "review", Completion: "all", Conclusion: config, ResourceID: "shared"}
	requireStoreErrorCode(t, validateProjectNodeConclusionElements(node), "invalid_project_node_conclusion")
	definition := ProjectDefinition{
		ReviewElements: []ProjectReviewElementDefinition{{Key: "evidence", TargetTypeID: "item", Title: "Evidence", WorkflowID: "evidence-flow",
			ConclusionNodeID: "decide", RequireCompletion: true}},
		NodeResources: []ProjectNodeResource{{ID: "shared", PlanDeliverables: &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{
			{ID: "binding", ElementKey: "evidence"},
		}}}},
		Workflows: []ProjectWorkflow{{ID: "flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{node}}}},
	}
	expanded, err := expandProjectReviewElements(definition)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateProjectNodeConclusionElements(expanded.Workflows[0].NodeFlow.Nodes[0]); err != nil {
		t.Fatalf("publication did not use resource's effective conclusion binding: %v", err)
	}
	definition.ReviewElements[0].RequireCompletion = false
	expanded, err = expandProjectReviewElements(definition)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateProjectNodeConclusionElements(expanded.Workflows[0].NodeFlow.Nodes[0]); err != nil {
		t.Fatalf("an existing optional binding can support a future required supplement: %v", err)
	}
}

func TestTemplateSimulationAggregatesActiveElementConclusions(t *testing.T) {
	config := reviewConclusion()
	config.Rules = []ProjectNodeConclusionRule{{OptionID: "nogo", Comparison: NodeConclusionVeto, Source: NodeConclusionRuleSourceElements,
		WhenOptionIDs: []string{NodeConclusionFailed}}}
	node := ProjectWorkflowNode{ID: "review", Completion: "all", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"reviewer"}, Conclusion: config, PlanDeliverables: &ProjectPlanDeliverables{
		Generate: []ProjectPlanDeliverableGeneration{{ID: "evidence", ConclusionNodeID: "decide", ElementKey: "api", Trimmable: true,
			Conditions: []ProjectNodeCondition{{FieldID: "urgent", Equals: json.RawMessage(`true`)}}}},
	}}
	flow := recordFlowSnapshot{NodeFlow: &ProjectNodeFlow{StartNodeID: node.ID, CompletedStatusID: "done", Nodes: []ProjectWorkflowNode{node}}}
	input := TemplateSimulationInput{NodeDeliverableOutcomes: map[string]map[string]string{"review": {"evidence": NodeConclusionFailed}}}
	if err := validateTemplateSimulationDeliverableInput(input); err != nil {
		t.Fatal(err)
	}
	values := map[string]json.RawMessage{"urgent": json.RawMessage(`true`)}
	deliverables, err := loadTemplateSimulationDeliverables(ProjectWorkItemType{}, flow.NodeFlow, input, values)
	if err != nil {
		t.Fatal(err)
	}
	state := newRecordNodeState(*flow.NodeFlow)
	record := Record{Revision: 1, RoleAssignments: map[string][]string{"reviewer": {"ana"}}}
	step := TemplateSimulationStep{ActorID: "ana", Action: "confirm", NodeID: "review", ConclusionID: "go"}
	if err := templateSimulationNodeStep(&record, flow, nil, nil, &state, step, nil, deliverables); err != nil {
		t.Fatal(err)
	}
	if got := state.Attempts[0]; got.State != nodeActive || got.Conclusion == nil || !got.Conclusion.Blocked || got.Conclusion.OptionID != "nogo" {
		t.Fatalf("active child's failure did not veto one-owner review: %+v", got)
	}
	_, err = loadTemplateSimulationDeliverables(ProjectWorkItemType{}, flow.NodeFlow, input, nil)
	requireStoreErrorCode(t, err, "invalid_template_simulation_deliverables")
	input.TrimmedNodeElementKeys = map[string][]string{"review": {"api"}}
	_, err = loadTemplateSimulationDeliverables(ProjectWorkItemType{}, flow.NodeFlow, input, values)
	requireStoreErrorCode(t, err, "invalid_template_simulation_review_element_trim")
	input.NodeDeliverableOutcomes = nil
	deliverables, err = loadTemplateSimulationDeliverables(ProjectWorkItemType{}, flow.NodeFlow, input, values)
	if err != nil || deliverables.nodeConclusionEvidence(node).ElementsEligible != 0 {
		t.Fatalf("a trimmed child entered the eligible count: %+v (%v)", deliverables, err)
	}
}
