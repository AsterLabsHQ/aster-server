package server_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestNodeFlowPublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	for _, tc := range []struct {
		name   string
		code   string
		change func(config *configmodel.ProjectDefinition, graph *configmodel.ProjectNodeFlow)
	}{
		{"cycle", "invalid_project_node_graph", func(_ *configmodel.ProjectDefinition, graph *configmodel.ProjectNodeFlow) {
			graph.Edges = append(graph.Edges, configmodel.ProjectNodeEdge{From: "ship", To: "build"})
		}},
		{"disconnected node", "invalid_project_node_graph", func(_ *configmodel.ProjectDefinition, graph *configmodel.ProjectNodeFlow) {
			graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{ID: "detached", Name: "无入口", RoleIDs: []string{"qa"}})
		}},
		{"duplicate fallback", "invalid_project_node_branch", func(_ *configmodel.ProjectDefinition, graph *configmodel.ProjectNodeFlow) {
			graph.Edges[0].Otherwise = true
		}},
		{"nonancestor return", "invalid_project_node_return", func(_ *configmodel.ProjectDefinition, graph *configmodel.ProjectNodeFlow) {
			graph.Nodes[1].ReturnToNodeIDs = []string{"verify"}
		}},
		{"unbound role", "invalid_project_node_role", func(_ *configmodel.ProjectDefinition, graph *configmodel.ProjectNodeFlow) {
			graph.Nodes[1].RoleIDs = []string{"unbound-role"}
		}},
		{"unbound condition field", "invalid_project_node_condition", func(_ *configmodel.ProjectDefinition, graph *configmodel.ProjectNodeFlow) {
			graph.Edges[1].Condition.FieldID = "unbound"
		}},
		{"non-transition completion form", "invalid_project_node_form", func(config *configmodel.ProjectDefinition, _ *configmodel.ProjectNodeFlow) {
			config.Forms[1].Context = "detail"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, actor), tc.name)
			must(t, err)
			input := projectfixture.NodeFlowDefinition()
			tc.change(&input, input.Workflows[0].NodeFlow)
			_, err = projectfixture.PublishTemplate(ctx, world.Definition, definitionActorForAPITest(t, actor), space.ID, input)
			requireDomainError(t, err, http.StatusBadRequest, tc.code)
		})
	}
}

func TestRecordNodeFlowOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, actor), "节点流验证空间")
	must(t, err)
	configuration := projectfixture.NodeFlowDefinition()
	configuration.Workflows[0].NodeFlow.Nodes[4].CompletionTips = "核对交付清单"
	configuration.Types = append(configuration.Types, configmodel.ProjectWorkItemType{ID: "step", Key: "step", Name: "交付任务", IsTask: true,
		RoleIDs: []string{"lead"}, WorkflowIDs: []string{"step-flow"}, DefaultWorkflowID: "step-flow"})
	configuration.Workflows = append(configuration.Workflows, configmodel.ProjectWorkflow{ID: "step-flow", Key: "step-flow", Name: "任务确认",
		InitialStatusID: "draft", Statuses: slices.Clone(configuration.Workflows[0].Statuses), NodeFlow: &configmodel.ProjectNodeFlow{
			StartNodeID: "approve", InProgressStatusID: "building", CompletedStatusID: "released",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: "approve", Name: "确认", Completion: "any", RoleIDs: []string{"lead"}}},
		}})
	v1 := publishAPITestTemplate(t, world, actor, space.ID, configuration)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, actor, configmodel.CreateProjectInput{Name: "节点流验证项目", SpaceID: space.ID}, v1)
	must(t, err)
	qaOne := testworld.Actor{TenantID: actor.TenantID, MemberID: "zhou", RequestID: "node-first-vote"}
	qaTwo := testworld.Actor{TenantID: actor.TenantID, MemberID: "chen", RequestID: "node-second-vote"}
	developer := testworld.Actor{TenantID: actor.TenantID, MemberID: "lin", RequestID: "node-development"}
	for _, member := range []testworld.Actor{qaOne, qaTwo, developer} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	viewer := testworld.Actor{TenantID: actor.TenantID, MemberID: "fang"}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	input := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "贯通复杂节点",
		RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "developer": {developer.MemberID}, "qa": {qaOne.MemberID, qaTwo.MemberID}}}
	item, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, "node-flow-item")
	must(t, err)
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID)
	must(t, err)
	if flow.Revision != item.Revision || flow.Status != "draft" || flow.State != "active" || flow.WorkflowID != "delivery-flow" {
		t.Fatalf("new record did not start its pinned node flow: %+v", flow)
	}
	viewerIntake := requireNodeState(t, flow, "intake", "active")
	if viewerIntake.CanSubmit || viewerIntake.SubmissionRevision.Valid() || len(viewerIntake.SubmitFieldIDs) != 0 || len(viewerIntake.ReturnTargetNodeIDs) != 0 {
		t.Fatalf("viewer was offered a node action: %+v", viewerIntake)
	}
	requireNodeState(t, flow, "ship", "inactive")
	// nodeTargets describes what the caller can do with the item now.
	nodeTargets := func(caller testworld.Actor, want ...string) {
		t.Helper()
		result, err := world.WorkItems.RecordTransitionTargets(ctx, workItemActorForAPITest(t, caller), project.ID, []string{item.ID})
		must(t, err)
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, caller), project.ID, item.ID)
		must(t, err)
		var got []string
		for _, target := range result.Items[0].NodeTargets {
			wantTip := ""
			if target.Node.ID == "ship" && target.Action == "confirm" {
				wantTip = "核对交付清单"
			}
			if target.CompletionTips != wantTip {
				t.Fatalf("unexpected tip for %+v", target)
			}
			line := target.Action + " " + target.Node.ID
			if target.ReturnTo != nil {
				line += " to " + target.ReturnTo.ID
			}
			for _, flag := range []struct {
				name string
				set  bool
			}{{"allowed", target.Allowed}, {"waits", target.Waits}, {"requiresForm", target.RequiresForm}, {target.Code, target.Code != ""}, {"-> " + target.Status, target.Status != ""}} {
				if flag.set {
					line += " " + flag.name
				}
			}
			for _, node := range target.Opens {
				line += " " + node.ID
			}
			got = append(got, line)
			node := requireNodeState(t, flow, target.Node.ID, "active")
			if target.Attempt != node.Attempt || target.Node.Name == "" || target.Revision != "" && target.Revision != node.SubmissionRevision || target.Allowed != target.Revision.Valid() {
				t.Fatalf("target does not name the current round: %+v, node %+v", target, node)
			}
		}
		if result.Items[0].Code != "" || len(result.Items[0].Targets) != 0 || !slices.Equal(got, want) {
			t.Fatalf("node targets of %s = %q, want %q (%+v)", caller.MemberID, got, want, result.Items[0])
		}
	}
	nodeTargets(actor, "confirm intake allowed requiresForm -> building build quick")
	nodeTargets(developer, "confirm intake node_role_required")
	manualStatus := "released"
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &manualStatus})
	requireDomainError(t, err, http.StatusConflict, "record_uses_node_flow")
	otherProject, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "同租户另一个项目"})
	must(t, err)
	_, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), otherProject.ID, item.ID)
	requireStatus(t, err, http.StatusNotFound)
	foreign := testworld.Actor{TenantID: "node-other-tenant", MemberID: actor.MemberID}
	_, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, foreign), project.ID, item.ID)
	requireStatus(t, err, http.StatusNotFound)
	first := workitemmodel.RecordNodeActionInput{Revision: mismatchedApplicationNodeRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")}}
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, "intake", first)
	requireStatus(t, err, http.StatusForbidden)
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), otherProject.ID, item.ID, "intake", first)
	requireStatus(t, err, http.StatusNotFound)
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, foreign), project.ID, item.ID, "intake", first)
	requireStatus(t, err, http.StatusNotFound)
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{Revision: batchNodeActionFixtureRevision(t, world, actor, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm"})
	requireStatus(t, err, http.StatusBadRequest)
	ownerFlow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID)
	must(t, err)
	ownerIntake := requireNodeState(t, ownerFlow, "intake", "active")
	if !ownerIntake.CanSubmit || !ownerIntake.SubmissionRevision.Valid() || !slices.Equal(ownerIntake.SubmitFieldIDs, []string{"extended"}) {
		t.Fatalf("owner did not receive the intake form capability: %+v", ownerIntake)
	}
	first.Revision = ownerIntake.ActionRevision
	assertNodeActionRollback(t, db, world, actor, project.ID, ownerFlow, first)

	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "intake", first)
	must(t, err)
	if flow.Status != "building" || flow.Revision != ownerFlow.Revision+1 {
		t.Fatalf("first confirmation did not advance the aggregate status and revision: %+v", flow)
	}
	requireNodeState(t, flow, "build", "active")
	verify := requireNodeState(t, flow, "verify", "active")
	firstReviewerFlow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, qaOne), project.ID, item.ID)
	must(t, err)
	firstReviewerNode := requireNodeState(t, firstReviewerFlow, "verify", "active")
	if !firstReviewerNode.CanSubmit || !firstReviewerNode.SubmissionRevision.Valid() || !slices.Equal(firstReviewerNode.SubmitFieldIDs, []string{"evidence"}) {
		t.Fatalf("the assigned reviewer did not receive the writable form: %+v", firstReviewerNode)
	}
	requireNodeState(t, flow, "quick", "skipped")
	requireNodeState(t, flow, "ship", "inactive")
	nodeTargets(developer, "confirm build allowed -> building", "confirm verify node_role_required")
	nodeTargets(qaOne, "confirm build node_role_required", "confirm verify allowed waits node_intent_waiting_for_countersignatures -> building")
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "intake", first)
	requireDomainError(t, err, http.StatusConflict, "node_not_active")
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{Revision: mismatchedApplicationNodeRevision, Attempt: verify.Attempt, Action: "confirm"})
	requireDomainError(t, err, http.StatusForbidden, "node_role_required")
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, qaOne), project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{Revision: batchNodeActionFixtureRevision(t, world, qaOne, project.ID, item.ID, "verify"), Attempt: verify.Attempt,
		Action: "confirm", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"提前提交的验证记录"`)}})
	requireDomainError(t, err, http.StatusBadRequest, "node_values_requires_completion")

	draftState, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, actor), project.ID)
	must(t, err)
	newDraft := draftState.Configuration
	newDraft.Workflows[0].NodeFlow.Nodes[4].Name = "新版交付节点"
	newDraft.Workflows[0].Statuses[2].ID = "released-v2"
	newDraft.Workflows[0].NodeFlow.CompletedStatusID = "released-v2"
	v2 := publishAPITestTemplate(t, world, actor, space.ID, newDraft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, world, actor, project.ID, v2)
	must(t, err)
	newItem, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, "node-flow-v2-item")
	must(t, err)
	newFlow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, newItem.ID)
	must(t, err)
	if newFlow.NodeFlow.CompletedStatusID != "released-v2" ||
		newFlow.NodeFlow.Nodes[4].Name != "新版交付节点" {
		t.Fatalf("new record did not use adopted node definitions: %+v", newFlow)
	}

	beforeVote := flow
	vote := workitemmodel.RecordNodeActionInput{Revision: firstReviewerNode.ActionRevision, Attempt: verify.Attempt, Action: "confirm"}
	type nodeOutcome struct {
		flow configmodel.RecordNodeFlow
		err  error
	}
	votes := make(chan nodeOutcome, 2)
	for range 2 {
		go func() {
			updated, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, qaOne), project.ID, item.ID, "verify", vote)
			votes <- nodeOutcome{flow: updated, err: err}
		}()
	}
	for range 2 {
		result := <-votes
		if result.err != nil {
			requireDomainError(t, result.err, http.StatusConflict, "node_already_confirmed")
			continue
		}
		if flow.Revision != beforeVote.Revision {
			t.Fatal("two commands confirmed the same vote")
		}
		flow = result.flow
	}
	verify = requireNodeState(t, flow, "verify", "active")
	if flow.Revision != beforeVote.Revision+1 || !slices.Equal(verify.ConfirmedMemberIDs, []string{qaOne.MemberID}) {
		t.Fatalf("first vote went missing or was counted twice: %+v", flow)
	}
	lastReviewerFlow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, qaTwo), project.ID, item.ID)
	must(t, err)
	lastReviewerNode := requireNodeState(t, lastReviewerFlow, "verify", "active")
	if !lastReviewerNode.CanSubmit || !lastReviewerNode.SubmissionRevision.Valid() || !slices.Equal(lastReviewerNode.SubmitFieldIDs, firstReviewerNode.SubmitFieldIDs) {
		t.Fatalf("form admission depended on the order of the votes: %+v", lastReviewerNode)
	}
	vote.Revision = batchNodeActionFixtureRevision(t, world, qaOne, project.ID, item.ID, "verify")
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, qaOne), project.ID, item.ID, "verify", vote)
	requireDomainError(t, err, http.StatusConflict, "node_already_confirmed")

	confirm := func(principal testworld.Actor, nodeID string, values map[string]json.RawMessage) {
		t.Helper()
		current := requireNodeState(t, flow, nodeID, "active")
		updated, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, principal), project.ID, item.ID, nodeID,
			workitemmodel.RecordNodeActionInput{Revision: batchNodeActionFixtureRevision(t, world, principal, project.ID, item.ID, nodeID), Attempt: current.Attempt, Action: "confirm", Values: values})
		must(t, err)
		if updated.Revision != flow.Revision+1 {
			t.Fatalf("node command did not advance one revision: %+v", updated)
		}
		flow = updated
	}
	confirm(developer, "build", nil)
	requireNodeState(t, flow, "ship", "inactive")
	nodeTargets(qaOne, "confirm verify node_already_confirmed")
	nodeTargets(qaTwo, "confirm verify allowed requiresForm -> building ship")
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, qaTwo), project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{Revision: batchNodeActionFixtureRevision(t, world, qaTwo, project.ID, item.ID, "verify"), Attempt: verify.Attempt, Action: "confirm"})
	requireStatus(t, err, http.StatusBadRequest)
	confirm(qaTwo, "verify", map[string]json.RawMessage{"evidence": json.RawMessage(`"第二位验证人"`)})
	ship := requireNodeState(t, flow, "ship", "active")
	ownerFlow, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID)
	must(t, err)
	ownerShip := requireNodeState(t, ownerFlow, "ship", "active")
	if !slices.Equal(ownerShip.ReturnTargetNodeIDs, []string{"intake"}) {
		t.Fatalf("only completed upstream targets should be offered: %+v", ownerShip)
	}
	nodeTargets(actor, "confirm ship allowed -> released", "return ship to intake allowed -> draft intake")
	if flow.NodeFlow.CompletedStatusID != "released" {
		t.Fatalf("in-flight record adopted a newer node definition: %+v", flow)
	}
	returnInput := workitemmodel.RecordNodeActionInput{Revision: ownerShip.ActionRevision, Attempt: ship.Attempt, Action: "return", TargetNodeID: "quick", Reason: "应改走快速验证"}
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "ship", returnInput)
	requireDomainError(t, err, http.StatusConflict, "invalid_node_return")
	returnInput.TargetNodeID, returnInput.Reason = "intake", " "
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "ship", returnInput)
	requireStatus(t, err, http.StatusBadRequest)
	returnInput.Reason = "修改验证范围"
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "ship", returnInput)
	must(t, err)
	intake := requireNodeState(t, flow, "intake", "active")
	if intake.Attempt != 2 || flow.Status != "draft" {
		t.Fatalf("return to start did not produce a new attempt and reset aggregate status: %+v", flow)
	}
	oldVerification := requireNodeAttempt(t, flow, "verify", 1)
	returnedShip := requireNodeAttempt(t, flow, "ship", ship.Attempt)
	if oldVerification.InvalidatedAt == nil || len(oldVerification.Votes) != 2 ||
		!slices.ContainsFunc(oldVerification.Votes, func(vote configmodel.RecordNodeVote) bool { return vote.MemberID == qaOne.MemberID }) ||
		!slices.ContainsFunc(oldVerification.Votes, func(vote configmodel.RecordNodeVote) bool { return vote.MemberID == qaTwo.MemberID }) ||
		returnedShip.ReturnTargetNodeID != "intake" || returnedShip.ReturnReason != returnInput.Reason || returnedShip.ReturningMemberID != actor.MemberID {
		t.Fatalf("return erased prior votes or its reason/actor: verify=%+v ship=%+v", oldVerification, returnedShip)
	}
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, actor, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
	})
	requireDomainError(t, err, http.StatusConflict, "node_attempt_conflict")
	confirm(actor, "intake", map[string]json.RawMessage{"extended": json.RawMessage("false")})
	requireNodeState(t, flow, "verify", "skipped")
	requireNodeState(t, flow, "quick", "active")
	confirm(qaOne, "quick", nil)
	requireNodeState(t, flow, "ship", "inactive")
	confirm(developer, "build", nil)
	requireNodeState(t, flow, "ship", "active")
	confirm(actor, "ship", nil)
	if flow.State != "completed" || flow.Status != "released" {
		t.Fatalf("completed node flow did not project its pinned status: %+v", flow)
	}
	nodeTargets(actor)
	stored, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID)
	must(t, err)
	if stored.Status != flow.Status || stored.Revision != flow.Revision || string(stored.Values["extended"]) != "false" {
		t.Fatalf("node execution diverged from the work-item projection: %+v", stored)
	}
	t.Run("revoked votes stay historical and current voters can finalize", func(t *testing.T) {
		exerciseNodeVoteRevocation(t, db, world, actor, qaOne, qaTwo, project.ID, newItem.ID)
	})
	t.Run("bounded history keeps the old parallel branch and attempt counters", func(t *testing.T) {
		exerciseBoundedNodeHistory(t, db, world, actor)
	})
	t.Run("template tasks require completed predecessors before confirmation", func(t *testing.T) {
		exerciseNodeTaskPredecessors(t, world, actor, project.ID, newItem.ID)
	})
}

func exerciseNodeVoteRevocation(t *testing.T, db *sql.DB, world *projectfixture.World, owner, first, second testworld.Actor, projectID, recordID string) {
	t.Helper()
	ctx := t.Context()
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), projectID, recordID)
	must(t, err)
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), projectID, recordID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, owner, projectID, recordID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	vote := workitemmodel.RecordNodeActionInput{Revision: batchNodeActionFixtureRevision(t, world, first, projectID, recordID, "verify"), Attempt: 1, Action: "confirm"}
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, first), projectID, recordID, "verify", vote)
	must(t, err)
	confirmedRevision := flow.Revision
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), projectID, first.MemberID, "viewer")
	must(t, err)
	flow, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), projectID, recordID)
	must(t, err)
	node := requireNodeState(t, flow, "verify", "active")
	revoked := requireNodeAttempt(t, flow, "verify", 1)
	if flow.Revision != confirmedRevision+1 || len(node.ConfirmedMemberIDs) != 0 || len(revoked.Votes) != 1 || revoked.Votes[0].RevokedAt == nil {
		t.Fatalf("role downgrade did not remove eligibility while retaining vote history: %+v", flow)
	}
	var revocationEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'work_item.node_confirmations_revoked'
		  AND payload->'resource'->>'type' = 'work_item' AND payload->'resource'->>'id' = $3
		  AND (payload->'resource'->>'revision')::bigint = $4
		  AND payload->'data' = '{"attempts":[{"nodeId":"verify","attempt":1}]}'::jsonb`,
		owner.TenantID, projectID, recordID, flow.Revision).Scan(&revocationEvents))
	if revocationEvents != 1 {
		t.Fatalf("expected one precise revocation event, got %d", revocationEvents)
	}
	for _, reader := range []testworld.Actor{owner, second, first} {
		history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, reader), projectID, recordID, workitemmodel.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
			return entry.Type == "work_item.node_confirmations_revoked"
		})
		if index < 0 || string(history.Items[index].Data) != `{"attempts":[{"attempt":1,"nodeId":"verify"}]}` {
			t.Fatalf("revocation history mismatch for %s: %+v", reader.MemberID, history.Items)
		}
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), projectID, first.MemberID, "editor")
	must(t, err)
	vote.Revision = batchNodeActionFixtureRevision(t, world, first, projectID, recordID, "verify")
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, first), projectID, recordID, "verify", vote)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), projectID, second.MemberID, "viewer")
	must(t, err)
	vote.Revision = batchNodeActionFixtureRevision(t, world, first, projectID, recordID, "verify")
	vote.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"剩余验证人完成会签"`)}
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, first), projectID, recordID, "verify", vote)
	must(t, err)
	node = requireNodeState(t, flow, "verify", "completed")
	completed := requireNodeAttempt(t, flow, "verify", 1)
	if len(completed.Votes) != 2 || !slices.Equal(node.ConfirmedMemberIDs, []string{first.MemberID}) {
		t.Fatalf("confirmed voter could not finalize or received a duplicate vote: %+v", completed)
	}
	var completionEvents, confirmationEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type = 'work_item.node_completed'),
		count(*) FILTER (WHERE event_type = 'work_item.node_confirmed') FROM event_outbox
		WHERE tenant_id = $1 AND project_id = $2 AND payload->'resource'->>'id' = $3
		  AND (payload->'resource'->>'revision')::bigint = $4`, owner.TenantID, projectID, recordID, flow.Revision).Scan(&completionEvents, &confirmationEvents))
	if completionEvents != 1 || confirmationEvents != 0 {
		t.Fatalf("finalization emitted wrong completion/confirmation events: %d/%d", completionEvents, confirmationEvents)
	}
}

func exerciseBoundedNodeHistory(t *testing.T, db *sql.DB, world *projectfixture.World, actor testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, actor), "长节点历史验证空间")
	must(t, err)
	input := projectfixture.NodeFlowDefinition()
	graph := input.Workflows[0].NodeFlow
	graph.Nodes[2].Completion = "any"
	graph.Nodes[3].ReturnToNodeIDs = []string{"verify"}
	graph.Nodes[4].ReturnToNodeIDs = nil
	graph.Edges = []configmodel.ProjectNodeEdge{
		{From: "intake", To: "build"}, {From: "intake", To: "verify"}, {From: "verify", To: "quick"},
		{From: "build", To: "ship"}, {From: "quick", To: "ship"},
	}
	release := publishAPITestTemplate(t, world, actor, space.ID, input)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, actor, configmodel.CreateProjectInput{
		Name: "长节点历史验证项目", SpaceID: space.ID}, release)
	must(t, err)
	item, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "长时运行的并行分支",
		RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "developer": {actor.MemberID}, "qa": {actor.MemberID}},
	}, "large-node-history-item")
	must(t, err)
	assertNodeLedgerConstraints(t, db, actor.TenantID, project.ID, item.ID)
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID)
	must(t, err)
	act := func(nodeID string, command workitemmodel.RecordNodeActionInput) {
		t.Helper()
		active := requireNodeState(t, flow, nodeID, "active")
		command.Revision, command.Attempt = active.ActionRevision, active.Attempt
		flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, nodeID, command)
		must(t, err)
	}
	act("intake", workitemmodel.RecordNodeActionInput{Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")}})
	verify := workitemmodel.RecordNodeActionInput{Action: "confirm", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"验证记录"`)}}
	const returns = 52
	for i := 1; i <= returns; i++ {
		act("verify", verify)
		if quick := requireNodeState(t, flow, "quick", "active"); quick.Attempt != i {
			t.Fatalf("expected quick check attempt %d, got %d", i, quick.Attempt)
		}
		act("quick", workitemmodel.RecordNodeActionInput{Action: "return", TargetNodeID: "verify", Reason: "再验证一次"})
	}
	flow, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID)
	must(t, err)
	build := requireNodeState(t, flow, "build", "active")
	checking := requireNodeState(t, flow, "verify", "active")
	if len(flow.Attempts) != 100 || !flow.HasOlderAttempts || build.Attempt != 1 || checking.Attempt != returns+1 {
		t.Fatalf("bounded history lost the old current node or an attempt counter: build=%+v verify=%+v size=%d older=%t",
			build, checking, len(flow.Attempts), flow.HasOlderAttempts)
	}
	var storedAttempts int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_node_attempts WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3`,
		actor.TenantID, project.ID, item.ID).Scan(&storedAttempts))
	if storedAttempts != 3+returns*2 {
		t.Fatalf("expected the full ledger to remain stored, got %d attempts", storedAttempts)
	}
	act("verify", verify)
	requireNodeState(t, flow, "quick", "active")
	act("quick", workitemmodel.RecordNodeActionInput{Action: "confirm"})
	requireNodeState(t, flow, "ship", "inactive")
	act("build", workitemmodel.RecordNodeActionInput{Action: "confirm"})
	act("ship", workitemmodel.RecordNodeActionInput{Action: "confirm"})
	if flow.State != "completed" || flow.Status != graph.CompletedStatusID {
		t.Fatalf("old parallel branch could not complete its join: %s/%s", flow.State, flow.Status)
	}
}

func exerciseNodeTaskPredecessors(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, parentID string) {
	t.Helper()
	ctx := t.Context()
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, actor), projectID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "node-steps", Name: "节点任务模板", ParentTypeID: "delivery",
		Items: []configmodel.TaskTemplateItem{
			{ID: "prepare", TypeID: "step", Title: "准备"},
			{ID: "deliver", TypeID: "step", Title: "提交", DependsOn: []string{"prepare"}},
		}}}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), projectID, projectContent(config))
	must(t, err)
	application, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, actor), projectID, parentID, "node-steps", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	if len(application.Items) != 2 || application.Items[1].WorkflowID != "step-flow" ||
		!slices.Equal(application.Items[1].PredecessorIDs, []string{application.Items[0].ID}) {
		t.Fatalf("template tasks lost node workflow or predecessor links: %+v", application.Items)
	}
	for i, item := range application.Items {
		application.Items[i], err = updateAPITestRecord(t, world.WorkItems, ctx, actor, projectID, item.ID, workitemtx.UpdateRecordTxInput{
			Revision: item.Revision, RoleAssignments: map[string][]string{"lead": {actor.MemberID}},
		})
		must(t, err)
	}
	predecessor, successor := application.Items[0], application.Items[1]
	confirm := func(item workitemmodel.Record) (configmodel.RecordNodeFlow, error) {
		return world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), projectID, item.ID, "approve", workitemmodel.RecordNodeActionInput{
			Revision: batchNodeActionFixtureRevision(t, world, actor, projectID, item.ID, "approve"), Attempt: 1, Action: "confirm",
		})
	}
	_, err = confirm(successor)
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	blocked, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), projectID, successor.ID)
	must(t, err)
	asserted := requireNodeState(t, blocked, "approve", "active")
	if blocked.Revision != successor.Revision || len(asserted.ConfirmedMemberIDs) != 0 {
		t.Fatalf("blocked node confirmation changed task revision or votes: %+v", blocked)
	}
	for _, item := range []workitemmodel.Record{predecessor, successor} {
		finished, err := confirm(item)
		must(t, err)
		if finished.State != "completed" || finished.Status != "released" {
			t.Fatalf("eligible dependent task could not complete: %+v", finished)
		}
	}
}

func assertNodeActionRollback(t *testing.T, db *sql.DB, world *projectfixture.World, actor testworld.Actor, projectID string, before configmodel.RecordNodeFlow, command workitemmodel.RecordNodeActionInput) {
	t.Helper()
	ctx := t.Context()
	events := func() [2]int {
		t.Helper()
		var count [2]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND project_id = $2)`, actor.TenantID, projectID).Scan(&count[0], &count[1]))
		return count
	}
	beforeEvents := events()
	_, err := db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_node_flow_event CHECK (event_type = 'only_test_placeholder') NOT VALID`)
	must(t, err)
	_, actionErr := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), projectID, before.RecordID, "intake", command)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_node_flow_event`)
	must(t, err)
	if actionErr == nil {
		t.Fatal("node command did not roll back when outbox insertion failed")
	}
	after, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), projectID, before.RecordID)
	must(t, err)
	var valueWritten bool
	must(t, db.QueryRowContext(ctx, `SELECT attributes ? 'extended' FROM records WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		actor.TenantID, projectID, before.RecordID).Scan(&valueWritten))
	if !reflect.DeepEqual(before, after) || events() != beforeEvents || valueWritten {
		t.Fatalf("failed node action left state, form values or an event: before=%+v after=%+v", before, after)
	}
}
