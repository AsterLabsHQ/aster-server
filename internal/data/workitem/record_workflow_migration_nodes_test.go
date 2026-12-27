package workitem

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

var workflowMigrationTestTime = time.Unix(17, 0).UTC()

func TestRecordWorkflowMigrationCarriesCompletedApprovalAndBranchWithoutCastingVotes(t *testing.T) {
	previous := workflowMigrationTestFlow("start", "review", "fallback")
	previous.NodeFlow.Edges = []configmodel.ProjectNodeEdge{
		{From: "start", To: "review", Condition: &configmodel.ProjectNodeCondition{FieldID: "needed", Equals: json.RawMessage("true")}},
		{From: "start", To: "fallback", Otherwise: true},
	}
	target := workflowMigrationTestFlow("start", "approved-review", "fallback")
	target.NodeFlow.Edges = []configmodel.ProjectNodeEdge{
		{From: "start", To: "fallback", Otherwise: true},
		{From: "start", To: "approved-review", Condition: &configmodel.ProjectNodeCondition{FieldID: "needed", Equals: json.RawMessage("true")}},
	}
	old := workflowMigrationTestTime.Add(-time.Hour)
	votes := []configmodel.RecordNodeVote{{MemberID: "alice", ConfirmedAt: old}}
	source := recordNodeState{Attempts: []configmodel.RecordNodeAttempt{
		{NodeID: "approved-review", Attempt: 3, State: nodeActive, InvalidatedAt: &old},
		{NodeID: "start", Attempt: 2, State: nodeCompleted, Votes: votes, SelectedSuccessorIDs: []string{"review"}, ClosedAt: &old},
		{NodeID: "review", Attempt: 1, State: nodeActive, Votes: votes},
		{NodeID: "fallback", Attempt: 1, State: nodeSkipped, ClosedAt: &old},
	}}
	next, changes, err := planRecordWorkflowMigrationNodes(&previous, source, target,
		map[string]json.RawMessage{"needed": json.RawMessage("false")},
		[]RecordWorkflowMigrationNodeMapping{{SourceNodeID: "review", TargetNodeID: "approved-review"}}, nil, workflowMigrationTestTime)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []int{1, 2, 3} {
		prior := source.Attempts[index]
		archived := next.Attempts[index]
		if prior.InvalidatedAt != nil || archived.InvalidatedAt == nil || !archived.ArchivedByWorkflowMigration ||
			!reflect.DeepEqual(prior.Votes, archived.Votes) || !reflect.DeepEqual(prior.ClosedAt, archived.ClosedAt) {
			t.Fatalf("source attempt %d was mutated or not archived: prior=%+v archived=%+v", index, prior, archived)
		}
	}
	current := next.CurrentAttempts()
	root := next.Attempts[current["start"]]
	if root.State != nodeCompleted || root.Attempt != 3 || len(root.Votes) != 0 ||
		root.MigrationDisposition != migratedNodeCarried || root.MigratedFrom == nil || root.MigratedFrom.Attempt != 2 ||
		!reflect.DeepEqual(root.SelectedSuccessorIDs, []string{"approved-review"}) {
		t.Fatalf("completed approval or historical branch was not carried safely: %+v", root)
	}
	review := next.Attempts[current["approved-review"]]
	if review.State != nodeActive || review.Attempt != 4 || len(review.Votes) != 0 ||
		review.MigrationDisposition != migratedNodeRestarted || review.MigratedFrom.NodeID != "review" {
		t.Fatalf("renamed active node was not restarted with monotone history: %+v", review)
	}
	if next.Attempts[current["fallback"]].State != nodeSkipped ||
		changes[1].Action != "mapped" || changes[1].SourceState != nodeActive || changes[1].Disposition != migratedNodeRestarted {
		t.Fatalf("historical branch or preview result is wrong: %+v", changes)
	}
}

func TestRecordWorkflowMigrationExplicitCompletionRequiresInsertedReachableNodeAndForm(t *testing.T) {
	previous := workflowMigrationTestFlow("start", "review")
	target := workflowMigrationTestFlow("start", "collect", "verify", "review")
	target.NodeFlow.Nodes[1].FormID = "collect-form"
	target.Forms = map[string]*configmodel.RecordTransitionForm{
		"collect-form": {ID: "collect-form", Fields: []configmodel.Field{{ID: "note", Kind: "text", Required: true}}},
	}
	source := recordNodeState{Attempts: []configmodel.RecordNodeAttempt{
		{NodeID: "start", Attempt: 1, State: nodeCompleted, SelectedSuccessorIDs: []string{"review"}},
		{NodeID: "review", Attempt: 1, State: nodeActive},
	}}
	values := map[string]json.RawMessage{"note": json.RawMessage(`"已核对"`)}
	for _, tc := range []struct {
		name   string
		values map[string]json.RawMessage
		nodes  []string
		code   string
	}{
		{"missing form field", nil, []string{"collect"}, "workflow_migration_node_form_incomplete"},
		{"wrong field shape", map[string]json.RawMessage{"note": json.RawMessage("42")}, []string{"collect"}, "workflow_migration_node_form_incomplete"},
		{"mapped node cannot be explicitly completed", values, []string{"review"}, "invalid_workflow_migration_node_completion"},
		{"unreached node cannot be completed", values, []string{"verify"}, "workflow_migration_node_completion_unreachable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := planRecordWorkflowMigrationNodes(&previous, source, target, tc.values, nil, tc.nodes, workflowMigrationTestTime)
			requireWorkflowMigrationNodeError(t, err, tc.code)
		})
	}
	next, _, err := planRecordWorkflowMigrationNodes(&previous, source, target, values, nil, []string{"verify", "collect"}, workflowMigrationTestTime)
	if err != nil {
		t.Fatal(err)
	}
	current := next.CurrentAttempts()
	for _, id := range []string{"collect", "verify"} {
		attempt := next.Attempts[current[id]]
		if attempt.State != nodeCompleted || attempt.ClosedAt == nil || attempt.MigrationDisposition != migratedNodeComplete ||
			len(attempt.Votes) != 0 || attempt.MigratedFrom != nil {
			t.Fatalf("explicit administrative completion created a vote or lost the reason: %+v", attempt)
		}
	}
	if attempt := next.Attempts[current["review"]]; attempt.State != nodeActive || attempt.Attempt != 2 {
		t.Fatalf("existing active review did not restart beyond the inserted prerequisites: %+v", attempt)
	}
}

func TestRecordWorkflowMigrationRestartsChangedApprovalAndArchivesNodeToStatus(t *testing.T) {
	previous := workflowMigrationTestFlow("start", "review")
	target := workflowMigrationTestFlow("start", "review")
	target.NodeFlow.Nodes[0].Completion = "all"
	source := recordNodeState{Attempts: []configmodel.RecordNodeAttempt{
		{NodeID: "start", Attempt: 1, State: nodeCompleted, SelectedSuccessorIDs: []string{"review"}},
		{NodeID: "review", Attempt: 1, State: nodeCompleted},
	}}
	next, changes, err := planRecordWorkflowMigrationNodes(&previous, source, target, nil, nil, nil, workflowMigrationTestTime)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.CurrentAttempts()) != 1 || changes[0].State != nodeActive || changes[0].Disposition != migratedNodeRestarted ||
		changes[1].SourceState != nodeCompleted || changes[1].State != nodeInactive {
		t.Fatalf("changing signoff policy should reopen its prerequisite rather than fabricate votes: %+v", changes)
	}
	archived, removed, err := planRecordWorkflowMigrationNodes(&previous, source, recordFlowSnapshot{}, nil, nil, nil, workflowMigrationTestTime)
	if err != nil {
		t.Fatal(err)
	}
	if len(archived.CurrentAttempts()) != 0 || removed[0].Action != "removed" || removed[1].Action != "removed" {
		t.Fatalf("node-to-status migration lost removal preview or left active attempts: %+v %+v", archived, removed)
	}
	restarted, added, err := planRecordWorkflowMigrationNodes(nil, archived, target, nil, nil, nil, workflowMigrationTestTime.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if restarted.Attempts[restarted.CurrentAttempts()["start"]].Attempt != 2 || added[0].Action != "added" {
		t.Fatalf("status-to-node migration did not allocate after earlier attempts: %+v %+v", restarted, added)
	}
}

func TestAutomaticNodeRejectsMigrationConfirmation(t *testing.T) {
	automatic := workflowMigrationTestFlow("start")
	automatic.NodeFlow.Nodes[0].Completion, automatic.NodeFlow.Nodes[0].RoleIDs = automaticNodeCompletion, nil
	if options := workflowMigrationNodeOptions(&automatic); len(options) != 1 || !options[0].Automatic {
		t.Fatalf("workflow migration options do not identify the automatic node: %+v", options)
	}
	opened := recordNodeState{Attempts: []configmodel.RecordNodeAttempt{{NodeID: "start", Attempt: 1, State: nodeActive}}}
	_, _, err := planRecordWorkflowMigrationNodes(nil, recordNodeState{}, automatic, nil, nil, []string{"start"}, workflowMigrationTestTime)
	requireWorkflowMigrationNodeError(t, err, "node_automatic_completion_required")

	finishedAt := workflowMigrationTestTime.Add(-time.Hour)
	finished := recordNodeState{Attempts: []configmodel.RecordNodeAttempt{{NodeID: "start", Attempt: 1, State: nodeCompleted, ClosedAt: &finishedAt}}}
	synthesized := recordNodeState{Attempts: []configmodel.RecordNodeAttempt{{NodeID: "start", Attempt: 1, State: nodeCompleted, ClosedAt: &finishedAt,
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
			attempt := next.Attempts[next.CurrentAttempts()["start"]]
			if attempt.State != test.want || attempt.MigrationDisposition != test.disposition || len(attempt.Votes) != 0 {
				t.Fatalf("incorrect automatic migration state: %+v", attempt)
			}
		})
	}
}

func workflowMigrationTestFlow(ids ...string) recordFlowSnapshot {
	flow := recordFlowSnapshot{
		NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: ids[0]},
		Roles:    []configmodel.ProjectRoleDefinition{{ID: "qa", Key: "qa"}},
	}
	for i, id := range ids {
		flow.NodeFlow.Nodes = append(flow.NodeFlow.Nodes, configmodel.ProjectWorkflowNode{ID: id, Name: id, Completion: "any", AssigneeMode: nodeAssigneeModeRoleLinked,
			DefaultScheduleMode: configengine.NodeScheduleModeNodeTotal, RoleIDs: []string{"qa"}})
		if i > 0 {
			flow.NodeFlow.Edges = append(flow.NodeFlow.Edges, configmodel.ProjectNodeEdge{From: ids[i-1], To: id})
		}
	}
	return flow
}

func requireWorkflowMigrationNodeError(t *testing.T, err error, code string) {
	t.Helper()
	var got *errs.Error
	if !errors.As(err, &got) || got.Code != code {
		t.Fatalf("got %v, want issue code %s", err, code)
	}
}
