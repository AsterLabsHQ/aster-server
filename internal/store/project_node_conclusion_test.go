package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func reviewConclusion() *ProjectNodeConclusion {
	percent := 50
	return &ProjectNodeConclusion{
		Options: []ProjectNodeConclusionOption{
			{ID: "go", Name: "Go", Outcome: NodeConclusionPassed},
			{ID: "risk", Name: "Go with risk", Outcome: NodeConclusionPassed},
			{ID: "nogo", Name: "Not go", Outcome: NodeConclusionFailed},
		},
		Overall:          NodeConclusionOverallRule,
		Rules:            []ProjectNodeConclusionRule{{OptionID: "nogo", WhenOptionIDs: []string{"nogo"}, Comparison: NodeConclusionMoreThan, Percent: &percent}},
		FallbackOptionID: "go",
		RequirePass:      true,
	}
}

func requireStoreErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var domain *Error
	if !errors.As(err, &domain) || domain.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func TestNormalizeProjectNodeConclusion(t *testing.T) {
	valid := reviewConclusion()
	if err := normalizeProjectNodeConclusion(valid, "all"); err != nil {
		t.Fatal(err)
	}
	if valid.Comment != NodeConclusionCommentOptional {
		t.Fatalf("comment mode = %q, want optional default", valid.Comment)
	}
	single := reviewConclusion()
	single.Overall, single.Rules, single.FallbackOptionID = "", nil, ""
	if err := normalizeProjectNodeConclusion(single, "any"); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*ProjectNodeConclusion) string{
		"automatic node":   func(*ProjectNodeConclusion) string { return automaticNodeCompletion },
		"one option":       func(c *ProjectNodeConclusion) string { c.Options = c.Options[:1]; return "all" },
		"duplicate option": func(c *ProjectNodeConclusion) string { c.Options[1].ID = "go"; return "all" },
		"unknown outcome":  func(c *ProjectNodeConclusion) string { c.Options[0].Outcome = "maybe"; return "all" },
		"only failures": func(c *ProjectNodeConclusion) string {
			c.Options[0].Outcome, c.Options[1].Outcome = "failed", "failed"
			return "all"
		},
		"comment mode":        func(c *ProjectNodeConclusion) string { c.Comment = "always"; return "all" },
		"rule on any node":    func(*ProjectNodeConclusion) string { return "any" },
		"missing overall":     func(c *ProjectNodeConclusion) string { c.Overall = ""; return "all" },
		"independent rules":   func(c *ProjectNodeConclusion) string { c.Overall = NodeConclusionOverallIndependent; return "all" },
		"no rules":            func(c *ProjectNodeConclusion) string { c.Rules = nil; return "all" },
		"unknown fallback":    func(c *ProjectNodeConclusion) string { c.FallbackOptionID = "later"; return "all" },
		"unknown rule option": func(c *ProjectNodeConclusion) string { c.Rules[0].OptionID = "later"; return "all" },
		"unknown counted":     func(c *ProjectNodeConclusion) string { c.Rules[0].WhenOptionIDs = []string{"later"}; return "all" },
		"duplicate counted": func(c *ProjectNodeConclusion) string {
			c.Rules[0].WhenOptionIDs = []string{"nogo", "nogo"}
			return "all"
		},
		"percent above 100":    func(c *ProjectNodeConclusion) string { *c.Rules[0].Percent = 101; return "all" },
		"more than everything": func(c *ProjectNodeConclusion) string { *c.Rules[0].Percent = 100; return "all" },
		"comparison":           func(c *ProjectNodeConclusion) string { c.Rules[0].Comparison = "about"; return "all" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			conclusion := reviewConclusion()
			completion := mutate(conclusion)
			requireStoreErrorCode(t, normalizeProjectNodeConclusion(conclusion, completion), "invalid_project_node_conclusion")
		})
	}
}

func TestProjectNodeConclusionRuleEvaluation(t *testing.T) {
	conclusion := *reviewConclusion()
	half, zero := 50, 0
	conclusion.Rules = []ProjectNodeConclusionRule{
		{OptionID: "nogo", WhenOptionIDs: []string{"nogo"}, Comparison: NodeConclusionMoreThan, Percent: &half},
		{OptionID: "risk", WhenOptionIDs: []string{"risk", "nogo"}, Comparison: NodeConclusionAtLeast, Percent: &zero},
	}
	for name, test := range map[string]struct {
		personal []string
		want     string
	}{
		"all go":               {[]string{"go", "go", "go"}, "go"},
		"one of three failing": {[]string{"go", "nogo", "go"}, "risk"},
		"exactly half failing": {[]string{"go", "nogo"}, "risk"},
		"two of three failing": {[]string{"nogo", "nogo", "go"}, "nogo"},
		"one risky":            {[]string{"go", "risk", "go", "go"}, "risk"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := evaluateProjectNodeConclusion(conclusion, test.personal, recordNodeConclusionEvidence{}); got != test.want {
				t.Fatalf("evaluate(%v) = %q, want %q", test.personal, got, test.want)
			}
		})
	}
}

func reviewNodeAttempt(votes ...RecordNodeVote) RecordNodeAttempt {
	return RecordNodeAttempt{NodeID: "review", Attempt: 1, State: nodeActive, Votes: votes}
}

func TestCheckRecordNodeConclusionBlocksFailedReview(t *testing.T) {
	node := ProjectWorkflowNode{ID: "review", Completion: "all", Conclusion: reviewConclusion()}
	eligible := map[string]bool{"ana": true, "ben": true, "cy": true}
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	attempt := reviewNodeAttempt(
		RecordNodeVote{MemberID: "ana", ConfirmedAt: now, ConclusionID: "nogo"},
		RecordNodeVote{MemberID: "ben", ConfirmedAt: now, ConclusionID: "go"},
	)

	already, complete, conclusion, err := checkRecordNodeConfirmation(attempt, node, "cy", eligible,
		RecordNodeActionInput{ConclusionID: "nogo"}, false, now, recordNodeConclusionEvidence{})
	if err != nil || already || complete || conclusion == nil || !conclusion.Blocked || conclusion.OptionID != "nogo" ||
		conclusion.Source != NodeConclusionSourceRule {
		t.Fatalf("failed review = already %v complete %v conclusion %+v err %v", already, complete, conclusion, err)
	}
	_, _, _, err = checkRecordNodeConfirmation(attempt, node, "cy", eligible,
		RecordNodeActionInput{ConclusionID: "nogo", Values: map[string]json.RawMessage{"note": json.RawMessage(`"x"`)}}, false, now, recordNodeConclusionEvidence{})
	requireStoreErrorCode(t, err, "node_values_requires_completion")

	_, complete, conclusion, err = checkRecordNodeConfirmation(attempt, node, "cy", eligible,
		RecordNodeActionInput{ConclusionID: "go"}, false, now, recordNodeConclusionEvidence{})
	if err != nil || !complete || conclusion.OptionID != "go" || conclusion.Blocked {
		t.Fatalf("passing review = complete %v conclusion %+v err %v", complete, conclusion, err)
	}

	// After the blocked vote, ana may change her conclusion; an unchanged vote is refused.
	attempt.Votes = append(attempt.Votes, RecordNodeVote{MemberID: "cy", ConfirmedAt: now, ConclusionID: "nogo"})
	attempt.Conclusion = &RecordNodeConclusion{OptionID: "nogo", Outcome: NodeConclusionFailed, Source: NodeConclusionSourceRule, Blocked: true}
	_, _, _, err = checkRecordNodeConfirmation(attempt, node, "ana", eligible, RecordNodeActionInput{ConclusionID: "nogo"}, false, now, recordNodeConclusionEvidence{})
	requireStoreErrorCode(t, err, "node_conclusion_unchanged")
	already, complete, conclusion, err = checkRecordNodeConfirmation(attempt, node, "ana", eligible, RecordNodeActionInput{ConclusionID: "go"}, false, now, recordNodeConclusionEvidence{})
	if err != nil || !already || !complete || conclusion.OptionID != "go" {
		t.Fatalf("revised review = already %v complete %v conclusion %+v err %v", already, complete, conclusion, err)
	}
}

func TestCheckRecordNodeConclusionInputs(t *testing.T) {
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	eligible := map[string]bool{"ana": true, "ben": true}
	plain := ProjectWorkflowNode{ID: "build", Completion: "any"}
	_, _, _, err := checkRecordNodeConfirmation(reviewNodeAttempt(), plain, "ana", eligible, RecordNodeActionInput{ConclusionID: "go"}, false, now, recordNodeConclusionEvidence{})
	requireStoreErrorCode(t, err, "invalid_node_conclusion")

	review := ProjectWorkflowNode{ID: "review", Completion: "all", Conclusion: reviewConclusion()}
	_, _, _, err = checkRecordNodeConfirmation(reviewNodeAttempt(), review, "ana", eligible, RecordNodeActionInput{}, false, now, recordNodeConclusionEvidence{})
	requireStoreErrorCode(t, err, "node_conclusion_required")
	_, _, _, err = checkRecordNodeConfirmation(reviewNodeAttempt(), review, "ana", eligible,
		RecordNodeActionInput{ConclusionID: "go", OverallConclusionID: "go"}, false, now, recordNodeConclusionEvidence{})
	requireStoreErrorCode(t, err, "invalid_node_overall_conclusion")

	review.Conclusion.Comment = NodeConclusionCommentRequired
	_, _, _, err = checkRecordNodeConfirmation(reviewNodeAttempt(), review, "ana", eligible, RecordNodeActionInput{ConclusionID: "go"}, false, now, recordNodeConclusionEvidence{})
	requireStoreErrorCode(t, err, "node_conclusion_comment_required")

	independent := ProjectWorkflowNode{ID: "review", Completion: "all", Conclusion: reviewConclusion()}
	independent.Conclusion.Overall, independent.Conclusion.Rules, independent.Conclusion.FallbackOptionID = NodeConclusionOverallIndependent, nil, ""
	voted := reviewNodeAttempt(RecordNodeVote{MemberID: "ana", ConfirmedAt: now, ConclusionID: "go"})
	_, _, _, err = checkRecordNodeConfirmation(voted, independent, "ben", eligible, RecordNodeActionInput{ConclusionID: "go"}, false, now, recordNodeConclusionEvidence{})
	requireStoreErrorCode(t, err, "node_overall_conclusion_required")
	_, complete, conclusion, err := checkRecordNodeConfirmation(voted, independent, "ben", eligible,
		RecordNodeActionInput{ConclusionID: "go", OverallConclusionID: "risk"}, false, now, recordNodeConclusionEvidence{})
	if err != nil || !complete || conclusion.OptionID != "risk" || conclusion.Source != NodeConclusionSourceIndependent {
		t.Fatalf("independent review = complete %v conclusion %+v err %v", complete, conclusion, err)
	}

	// An override finishes the node with an explicit overall conclusion, even a failing one.
	_, complete, conclusion, err = checkRecordNodeConfirmation(reviewNodeAttempt(), review, "admin", eligible,
		RecordNodeActionInput{OverallConclusionID: "nogo"}, true, now, recordNodeConclusionEvidence{})
	if err != nil || !complete || conclusion.Source != NodeConclusionSourceOverride || conclusion.Blocked {
		t.Fatalf("override = complete %v conclusion %+v err %v", complete, conclusion, err)
	}
	_, _, _, err = checkRecordNodeConfirmation(reviewNodeAttempt(), review, "admin", eligible, RecordNodeActionInput{}, true, now, recordNodeConclusionEvidence{})
	requireStoreErrorCode(t, err, "node_overall_conclusion_required")
}

func TestRecordNodeConclusionSingleOwner(t *testing.T) {
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	node := ProjectWorkflowNode{ID: "review", Completion: "all", Conclusion: reviewConclusion()}
	// With one owner the personal conclusion is the overall one, so the rule's fallback never applies.
	_, complete, conclusion, err := checkRecordNodeConfirmation(reviewNodeAttempt(), node, "ana", map[string]bool{"ana": true},
		RecordNodeActionInput{ConclusionID: "risk"}, false, now, recordNodeConclusionEvidence{})
	if err != nil || !complete || conclusion.OptionID != "risk" || conclusion.Source != NodeConclusionSourceSingle {
		t.Fatalf("single owner = complete %v conclusion %+v err %v", complete, conclusion, err)
	}
}

func TestPreviewRecordNodeConclusion(t *testing.T) {
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	node := ProjectWorkflowNode{ID: "review", Completion: "all", Conclusion: reviewConclusion()}
	eligible := map[string]bool{"ana": true, "ben": true}
	attempt := reviewNodeAttempt(RecordNodeVote{MemberID: "ana", ConfirmedAt: now, ConclusionID: "nogo"})
	completing, overall := previewRecordNodeConclusion(node, attempt, eligible, "ben", true, recordNodeConclusionEvidence{})
	if overall || !slices.Equal(completing, []string{"go", "risk"}) {
		t.Fatalf("preview = %v overall %v", completing, overall)
	}
	if completing, _ := previewRecordNodeConclusion(node, attempt, eligible, "ben", false, recordNodeConclusionEvidence{}); completing != nil {
		t.Fatalf("incomplete votes preview = %v", completing)
	}
	node.Conclusion.Overall, node.Conclusion.Rules, node.Conclusion.FallbackOptionID = NodeConclusionOverallIndependent, nil, ""
	completing, overall = previewRecordNodeConclusion(node, attempt, eligible, "ben", true, recordNodeConclusionEvidence{})
	if !overall || len(completing) != 3 {
		t.Fatalf("independent preview = %v overall %v", completing, overall)
	}
}

func TestRecordNodeAttemptConfirmKeepsConclusion(t *testing.T) {
	now := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	attempt := reviewNodeAttempt(RecordNodeVote{MemberID: "ana", ConfirmedAt: now, ConclusionID: "nogo"})
	blocked := &RecordNodeConclusion{OptionID: "nogo", Outcome: NodeConclusionFailed, Blocked: true}
	confirmRecordNodeAttempt(&attempt, "ben", false, false, RecordNodeActionInput{ConclusionID: "nogo", Comment: "缺少接口评审"}, blocked, nil, nil, now)
	if attempt.State != nodeActive || attempt.Conclusion != blocked || attempt.Votes[1].Comment != "缺少接口评审" {
		t.Fatalf("blocked attempt = %+v", attempt)
	}
	confirmRecordNodeAttempt(&attempt, "ana", true, true, RecordNodeActionInput{ConclusionID: "go"},
		&RecordNodeConclusion{OptionID: "go", Outcome: NodeConclusionPassed}, nil, nil, now)
	if attempt.State != nodeCompleted || len(attempt.Votes) != 2 || attempt.Votes[0].ConclusionID != "go" || attempt.Conclusion.Blocked {
		t.Fatalf("revised attempt = %+v", attempt)
	}
	open := reviewNodeAttempt(RecordNodeVote{MemberID: "ana", ConfirmedAt: now, ConclusionID: "nogo"})
	open.Conclusion = blocked
	if !invalidateRecordNodeAttemptVotes(&open, "ana") || open.Conclusion != nil {
		t.Fatalf("revoked vote kept conclusion %+v", open.Conclusion)
	}
}

func TestTemplateSimulationReplaysReviewConclusions(t *testing.T) {
	flow := recordFlowSnapshot{InitialStatusID: "todo", NodeFlow: &ProjectNodeFlow{
		StartNodeID: "review", InProgressStatusID: "doing", CompletedStatusID: "done",
		Nodes: []ProjectWorkflowNode{{ID: "review", Completion: "all", RoleIDs: []string{"reviewer"}, Conclusion: reviewConclusion()}},
	}}
	record := Record{Revision: 1, Status: flow.InitialStatusID, Values: map[string]json.RawMessage{},
		RoleAssignments: map[string][]string{"reviewer": {"ana", "ben"}}}
	state := newRecordNodeState(*flow.NodeFlow)
	step := func(member, conclusion string) error {
		return templateSimulationNodeStep(&record, flow, nil, &state,
			TemplateSimulationStep{Action: "confirm", ActorID: member, NodeID: "review", ConclusionID: conclusion}, nil, templateSimulationDeliverables{})
	}
	assertNodeAssigneeModeError(t, step("ana", ""), "node_conclusion_required")
	assertNodeAssigneeModeError(t, step("ana", "nogo"), "")
	assertNodeAssigneeModeError(t, step("ben", "nogo"), "")
	if record.Status == "done" || state.Attempts[0].Conclusion == nil || !state.Attempts[0].Conclusion.Blocked {
		t.Fatalf("simulated failed review = status %s attempt %+v", record.Status, state.Attempts[0])
	}
	assertNodeAssigneeModeError(t, step("ben", "go"), "")
	if record.Status != "done" || state.Attempts[0].Conclusion.OptionID != "go" || state.Attempts[0].Votes[1].ConclusionID != "go" {
		t.Fatalf("simulated revised review = status %s attempt %+v", record.Status, state.Attempts[0])
	}
}

func TestSelectRecordNodeSuccessorsByConclusion(t *testing.T) {
	edges := []ProjectNodeEdge{
		{From: "review", To: "rework", ConclusionIDs: []string{"nogo"}},
		{From: "review", To: "record", ConclusionIDs: []string{"risk", "nogo"}},
		{From: "review", To: "ship", Otherwise: true},
	}
	for _, test := range []struct {
		conclusion *RecordNodeConclusion
		want       []string
	}{
		{&RecordNodeConclusion{OptionID: "nogo"}, []string{"rework", "record"}},
		{&RecordNodeConclusion{OptionID: "risk"}, []string{"record"}},
		{&RecordNodeConclusion{OptionID: "go"}, []string{"ship"}},
		{nil, []string{"ship"}},
	} {
		if got := selectRecordNodeSuccessors(edges, nil, test.conclusion); !slices.Equal(got, test.want) {
			t.Errorf("conclusion %+v selected %v, want %v", test.conclusion, got, test.want)
		}
	}
	attempt := RecordNodeAttempt{State: nodeActive, Conclusion: &RecordNodeConclusion{OptionID: "nogo"}}
	finishRecordNodeAttempt(&attempt, edges, nil, time.Now())
	if !slices.Equal(attempt.SelectedSuccessorIDs, []string{"rework", "record"}) {
		t.Fatalf("finish ignored the attempt conclusion: %v", attempt.SelectedSuccessorIDs)
	}
}

func TestProjectNodeEdgeConclusions(t *testing.T) {
	for name, edge := range map[string]ProjectNodeEdge{
		"with otherwise": {From: "a", To: "b", ConclusionIDs: []string{"go"}, Otherwise: true},
		"with condition": {From: "a", To: "b", ConclusionIDs: []string{"go"}, Condition: &ProjectNodeCondition{FieldID: "f", Equals: json.RawMessage("true")}},
		"duplicate":      {From: "a", To: "b", ConclusionIDs: []string{"go", "go"}},
		"invalid id":     {From: "a", To: "b", ConclusionIDs: []string{"not valid"}},
	} {
		if err := normalizeProjectNodeEdgeConclusions(&edge); err == nil {
			t.Errorf("%s: accepted %+v", name, edge)
		}
	}
	empty := ProjectNodeEdge{From: "a", To: "b", ConclusionIDs: []string{}}
	if err := normalizeProjectNodeEdgeConclusions(&empty); err != nil || empty.ConclusionIDs != nil {
		t.Fatalf("empty conclusions = %v, %v", empty.ConclusionIDs, err)
	}
	edge := ProjectNodeEdge{From: "review", To: "rework", ConclusionIDs: []string{"nogo"}}
	if err := validateProjectNodeEdgeConclusions(edge, ProjectWorkflowNode{ID: "review"}); err == nil {
		t.Fatal("accepted a conclusion branch from a node without conclusion")
	}
	if err := validateProjectNodeEdgeConclusions(edge, ProjectWorkflowNode{ID: "review", Conclusion: reviewConclusion()}); err != nil {
		t.Fatal(err)
	}
	edge.ConclusionIDs = []string{"maybe"}
	if err := validateProjectNodeEdgeConclusions(edge, ProjectWorkflowNode{ID: "review", Conclusion: reviewConclusion()}); err == nil {
		t.Fatal("accepted an unknown conclusion option")
	}
}

func TestPlanDeliverableConclusionRequirement(t *testing.T) {
	for _, test := range []struct {
		requirement, outcome string
		accepted             bool
	}{
		{PlanDeliverableConclusionPassed, NodeConclusionPassed, true},
		{PlanDeliverableConclusionPassed, NodeConclusionNeutral, false},
		{PlanDeliverableConclusionNotFailed, NodeConclusionNeutral, true},
		{PlanDeliverableConclusionNotFailed, NodeConclusionFailed, false},
	} {
		if got := planDeliverableConclusionAccepts(test.requirement, test.outcome); got != test.accepted {
			t.Errorf("%s accepts %s = %v", test.requirement, test.outcome, got)
		}
	}
	plan := &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{
		{ID: "api", TargetTypeID: "element", WorkflowID: "element-flow", ConclusionNodeID: "decide", Title: "接口",
			RequireCompletion: true, RequireConclusion: "maybe"},
	}}
	if err := normalizeProjectPlanDeliverables(&plan); err == nil {
		t.Fatal("accepted an unknown conclusion requirement")
	}
	plan.Generate[0].RequireConclusion, plan.Generate[0].WorkflowID = PlanDeliverableConclusionPassed, ""
	if err := normalizeProjectPlanDeliverables(&plan); err == nil {
		t.Fatal("accepted a conclusion node without a workflow")
	}
	plan.Generate[0].WorkflowID, plan.Generate[0].ConclusionNodeID = "element-flow", ""
	if err := normalizeProjectPlanDeliverables(&plan); err == nil {
		t.Fatal("accepted a conclusion requirement without a conclusion node")
	}
	plan.Generate[0].ConclusionNodeID = "decide"
	if err := normalizeProjectPlanDeliverables(&plan); err != nil {
		t.Fatal(err)
	}
	workflow := ProjectWorkflow{NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{
		{ID: "decide", Conclusion: &ProjectNodeConclusion{Options: []ProjectNodeConclusionOption{{ID: "risk", Outcome: NodeConclusionNeutral}}}},
		{ID: "signoff", Conclusion: &ProjectNodeConclusion{Options: []ProjectNodeConclusionOption{{ID: "ok", Outcome: NodeConclusionPassed}}}},
	}}}
	// Another node that could pass does not make the configured conclusion node acceptable.
	if err := checkPlanDeliverableConclusionWorkflow(workflow, plan.Generate[0]); err == nil {
		t.Fatal("accepted a conclusion node that cannot pass")
	}
	plan.Generate[0].RequireConclusion = PlanDeliverableConclusionNotFailed
	if err := checkPlanDeliverableConclusionWorkflow(workflow, plan.Generate[0]); err != nil {
		t.Fatal(err)
	}
	plan.Generate = append(plan.Generate,
		ProjectPlanDeliverableGeneration{ID: "conditional", RequireCompletion: true,
			Conditions: []ProjectNodeCondition{{FieldID: "required", Equals: json.RawMessage("true")}}},
		ProjectPlanDeliverableGeneration{ID: "optional"})
	if got := unconditionalRequiredPlanDeliverableIDs(plan); !slices.Equal(got, []string{"api"}) {
		t.Fatalf("unconditional required bindings = %v", got)
	}
}

func TestWorkflowMigrationKeepsConclusionsConsistent(t *testing.T) {
	review := ProjectWorkflowNode{ID: "review", Name: "评审", Completion: "any", Conclusion: reviewConclusion()}
	changed := review
	changed.Conclusion = cloneProjectNodeConclusion(review.Conclusion)
	changed.Conclusion.Options = changed.Conclusion.Options[:2]
	if compatibleRecordWorkflowMigrationApproval(recordFlowSnapshot{}, recordFlowSnapshot{}, review, changed, RecordNodeAttempt{}) {
		t.Fatal("carried an approval across different conclusion options")
	}
	err := validateRecordWorkflowMigrationCompletion(recordFlowSnapshot{}, review, nil)
	var domain *Error
	if !errors.As(err, &domain) || domain.Code != "workflow_migration_node_conclusion_required" {
		t.Fatalf("migration completed a conclusion node: %v", err)
	}
}

func TestTemplateSimulationDeliverableConclusions(t *testing.T) {
	plan := &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{
		{ID: "api", RequireCompletion: true, ConclusionNodeID: "decide", RequireConclusion: PlanDeliverableConclusionPassed},
		{ID: "ux", RequireCompletion: true, ConclusionNodeID: "decide", RequireConclusion: PlanDeliverableConclusionNotFailed},
	}}
	code := func(err error) string {
		var domain *Error
		if errors.As(err, &domain) {
			return domain.Code
		}
		return fmt.Sprint(err)
	}
	for _, test := range []struct {
		name      string
		completed []string
		outcomes  map[string]string
		want      string
	}{
		{"unfinished", []string{"api"}, map[string]string{"api": NodeConclusionFailed}, "plan_deliverable_incomplete"},
		{"unconcluded", []string{"api", "ux"}, map[string]string{"api": NodeConclusionPassed}, planDeliverableConclusionUnmetCode},
		{"neutral is not passed", []string{"api", "ux"}, map[string]string{"api": NodeConclusionNeutral, "ux": NodeConclusionNeutral},
			planDeliverableConclusionUnmetCode},
		{"met", []string{"api", "ux"}, map[string]string{"api": NodeConclusionPassed, "ux": NodeConclusionNeutral}, "<nil>"},
	} {
		if got := code(templateSimulationDeliverablesBlock(plan, test.completed, test.outcomes, nil, nil)); got != test.want {
			t.Errorf("%s: got %s, want %s", test.name, got, test.want)
		}
	}
	input := TemplateSimulationInput{CompletedNodeDeliverableIDs: map[string][]string{"review": {"api"}},
		NodeDeliverableOutcomes: map[string]map[string]string{"review": {"ux": NodeConclusionPassed}}}
	flow := &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: "review", PlanDeliverables: plan}}}
	_, err := loadTemplateSimulationDeliverables(ProjectWorkItemType{}, flow, input, nil)
	requireStoreErrorCode(t, err, "invalid_template_simulation_deliverables")
	input = TemplateSimulationInput{CompletedTaskDeliverableIDs: []string{"api"}, TaskDeliverableOutcomes: map[string]string{"api": "maybe"}}
	requireStoreErrorCode(t, validateTemplateSimulationDeliverableInput(input), "invalid_template_simulation_deliverables")
}
