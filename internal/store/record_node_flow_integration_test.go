package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func nodeFlowConfiguration() store.ProjectDefinition {
	return store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项",
			FieldBindings: []store.ProjectFieldBinding{{FieldID: "extended"}, {FieldID: "evidence"}},
			RoleIDs:       []string{"lead", "developer", "qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"}},
		Fields: []store.ProjectField{
			{ID: "extended", Key: "extended", Name: "需要完整验证", Kind: "boolean"},
			{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"},
			{ID: "unbound", Key: "unbound", Name: "未绑定字段", Kind: "boolean"},
		},
		Roles: []store.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"}, {ID: "developer", Key: "developer", Name: "实施人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true}, {ID: "unbound-role", Key: "unbound-role", Name: "外部角色"},
		},
		Workflows: []store.ProjectWorkflow{{ID: "delivery-flow", Key: "delivery-flow", Name: "分支交付", InitialStatusID: "draft", Statuses: []store.WorkflowStatus{
			{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "building", Name: "处理中", Category: "in_progress"}, {ID: "released", Name: "已交付", Category: "done"},
		}, NodeFlow: &store.ProjectNodeFlow{
			StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
			Nodes: []store.ProjectWorkflowNode{
				{ID: "intake", Name: "受理", Completion: "any", RoleIDs: []string{"lead"}, FormID: "routing-form"},
				{ID: "build", Name: "实施", Completion: "any", RoleIDs: []string{"developer"}},
				{ID: "verify", Name: "完整验证", Completion: "all", RoleIDs: []string{"qa"}, FormID: "verification-form"},
				{ID: "quick", Name: "快速检查", Completion: "any", RoleIDs: []string{"qa"}},
				{ID: "ship", Name: "交付", Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"intake", "quick"}},
			},
			Edges: []store.ProjectNodeEdge{
				{From: "intake", To: "build"},
				{From: "intake", To: "verify", Condition: &store.ProjectNodeCondition{FieldID: "extended", Equals: json.RawMessage("true")}},
				{From: "intake", To: "quick", Otherwise: true},
				{From: "build", To: "ship"}, {From: "verify", To: "ship"}, {From: "quick", To: "ship"},
			},
		}}},
		Forms: []store.ProjectForm{
			{ID: "routing-form", Key: "routing-form", Name: "选择验证路径", TypeID: "delivery", Context: "transition", Fields: []store.ProjectFormField{{FieldID: "extended", Required: true}}},
			{ID: "verification-form", Key: "verification-form", Name: "提交验证记录", TypeID: "delivery", Context: "transition", Fields: []store.ProjectFormField{{FieldID: "evidence", Required: true}}},
		},
	}
}

func exerciseNodeFlowPublication(t *testing.T, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		code   string
		change func(config *store.ProjectDefinition, graph *store.ProjectNodeFlow)
	}{
		{"cycle", "invalid_project_node_graph", func(_ *store.ProjectDefinition, graph *store.ProjectNodeFlow) {
			graph.Edges = append(graph.Edges, store.ProjectNodeEdge{From: "ship", To: "build"})
		}},
		{"disconnected node", "invalid_project_node_graph", func(_ *store.ProjectDefinition, graph *store.ProjectNodeFlow) {
			graph.Nodes = append(graph.Nodes, store.ProjectWorkflowNode{ID: "detached", Name: "无入口", RoleIDs: []string{"qa"}})
		}},
		{"duplicate fallback", "invalid_project_node_branch", func(_ *store.ProjectDefinition, graph *store.ProjectNodeFlow) {
			graph.Edges[0].Otherwise = true
		}},
		{"nonancestor return", "invalid_project_node_return", func(_ *store.ProjectDefinition, graph *store.ProjectNodeFlow) {
			graph.Nodes[1].ReturnToNodeIDs = []string{"verify"}
		}},
		{"unbound role", "invalid_project_node_role", func(_ *store.ProjectDefinition, graph *store.ProjectNodeFlow) {
			graph.Nodes[1].RoleIDs = []string{"unbound-role"}
		}},
		{"unbound condition field", "invalid_project_node_condition", func(_ *store.ProjectDefinition, graph *store.ProjectNodeFlow) {
			graph.Edges[1].Condition.FieldID = "unbound"
		}},
		{"non-transition completion form", "invalid_project_node_form", func(config *store.ProjectDefinition, _ *store.ProjectNodeFlow) {
			config.Forms[1].Context = "detail"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), tc.name)
			must(t, err)
			input := nodeFlowConfiguration()
			tc.change(&input, input.Workflows[0].NodeFlow)
			draft, err := saveDefinitionFixtureDraft(ctx, repo, actor, space.ID, input)
			must(t, err)
			_, err = publishDefinitionFixtureDraft(ctx, repo, actor, space.ID, draft.Revision)
			requireDomainError(t, err, http.StatusBadRequest, tc.code)
		})
	}
}

func exerciseRecordNodeFlow(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "节点流验证空间")
	must(t, err)
	publish := func(input store.ProjectDefinition) definitionVersion {
		t.Helper()
		saved, err := saveDefinitionFixtureDraft(ctx, repo, actor, space.ID, input)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, actor, space.ID, saved.Revision)
		must(t, err)
		return release
	}
	configuration := nodeFlowConfiguration()
	configuration.Types = append(configuration.Types, store.ProjectWorkItemType{ID: "step", Key: "step", Name: "交付任务", IsTask: true,
		RoleIDs: []string{"lead"}, WorkflowIDs: []string{"step-flow"}, DefaultWorkflowID: "step-flow"})
	configuration.Workflows = append(configuration.Workflows, store.ProjectWorkflow{ID: "step-flow", Key: "step-flow", Name: "任务确认",
		InitialStatusID: "draft", Statuses: slices.Clone(configuration.Workflows[0].Statuses), NodeFlow: &store.ProjectNodeFlow{
			StartNodeID: "approve", InProgressStatusID: "building", CompletedStatusID: "released",
			Nodes: []store.ProjectWorkflowNode{{ID: "approve", Name: "确认", Completion: "any", RoleIDs: []string{"lead"}}},
		}})
	v1 := publish(configuration)
	project, err := createProjectFromDefinition(ctx, repo, actor, store.CreateProjectInput{Name: "节点流验证项目", SpaceID: space.ID}, v1.Revision)
	must(t, err)
	qaOne := store.Principal{TenantID: actor.TenantID, MemberID: "zhou", RequestID: "node-first-vote"}
	qaTwo := store.Principal{TenantID: actor.TenantID, MemberID: "chen", RequestID: "node-second-vote"}
	developer := store.Principal{TenantID: actor.TenantID, MemberID: "lin", RequestID: "node-development"}
	for _, member := range []store.Principal{qaOne, qaTwo, developer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(actor), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	viewer := store.Principal{TenantID: actor.TenantID, MemberID: "fang"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(actor), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	input := store.CreateRecordInput{TypeID: "delivery", Title: "贯通复杂节点",
		RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "developer": {developer.MemberID}, "qa": {qaOne.MemberID, qaTwo.MemberID}}}
	item, err := createRecordForTest(repo, ctx, actor, project.ID, input, "node-flow-item")
	must(t, err)
	flow, err := repo.RecordNodeFlow(ctx, viewer, project.ID, item.ID)
	must(t, err)
	if flow.Revision != item.Revision || flow.Status != "draft" || flow.State != "active" || flow.WorkflowID != "delivery-flow" {
		t.Fatalf("new record did not start its pinned node flow: %+v", flow)
	}
	viewerIntake := requireNodeState(t, flow, "intake", "active")
	if viewerIntake.CanSubmit || viewerIntake.SubmissionRevision.Valid() || len(viewerIntake.SubmitFieldIDs) != 0 || len(viewerIntake.ReturnTargetNodeIDs) != 0 {
		t.Fatalf("viewer was offered a node action: %+v", viewerIntake)
	}
	requireNodeState(t, flow, "ship", "inactive")
	manualStatus := "released"
	_, err = updateRecordForTest(repo, ctx, actor, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Status: &manualStatus})
	requireDomainError(t, err, http.StatusConflict, "record_uses_node_flow")
	otherProject, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "同租户另一个项目"})
	must(t, err)
	_, err = repo.RecordNodeFlow(ctx, actor, otherProject.ID, item.ID)
	requireStatus(t, err, http.StatusNotFound)
	foreign := store.Principal{TenantID: "node-other-tenant", MemberID: actor.MemberID}
	_, err = repo.RecordNodeFlow(ctx, foreign, project.ID, item.ID)
	requireStatus(t, err, http.StatusNotFound)
	first := store.RecordNodeActionInput{Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")}}
	_, err = repo.ActOnRecordNode(ctx, viewer, project.ID, item.ID, "intake", first)
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.ActOnRecordNode(ctx, actor, otherProject.ID, item.ID, "intake", first)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.ActOnRecordNode(ctx, foreign, project.ID, item.ID, "intake", first)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "intake", store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, actor, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm"})
	requireStatus(t, err, http.StatusBadRequest)
	ownerFlow, err := repo.RecordNodeFlow(ctx, actor, project.ID, item.ID)
	must(t, err)
	ownerIntake := requireNodeState(t, ownerFlow, "intake", "active")
	if !ownerIntake.CanSubmit || !ownerIntake.SubmissionRevision.Valid() || !slices.Equal(ownerIntake.SubmitFieldIDs, []string{"extended"}) {
		t.Fatalf("owner did not receive the intake form capability: %+v", ownerIntake)
	}
	first.Revision = ownerIntake.ActionRevision
	assertNodeActionRollback(t, db, repo, actor, project.ID, ownerFlow, first)

	flow, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "intake", first)
	must(t, err)
	if flow.Status != "building" || flow.Revision != ownerFlow.Revision+1 {
		t.Fatalf("first confirmation did not advance the aggregate status and revision: %+v", flow)
	}
	requireNodeState(t, flow, "build", "active")
	verify := requireNodeState(t, flow, "verify", "active")
	firstReviewerFlow, err := repo.RecordNodeFlow(ctx, qaOne, project.ID, item.ID)
	must(t, err)
	firstReviewerNode := requireNodeState(t, firstReviewerFlow, "verify", "active")
	if !firstReviewerNode.CanSubmit || !firstReviewerNode.SubmissionRevision.Valid() || !slices.Equal(firstReviewerNode.SubmitFieldIDs, []string{"evidence"}) {
		t.Fatalf("the assigned reviewer did not receive the writable form: %+v", firstReviewerNode)
	}
	requireNodeState(t, flow, "quick", "skipped")
	requireNodeState(t, flow, "ship", "inactive")
	_, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "intake", first)
	requireDomainError(t, err, http.StatusConflict, "node_not_active")
	_, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "verify", store.RecordNodeActionInput{Revision: unrelatedNodeFixtureRevision, Attempt: verify.Attempt, Action: "confirm"})
	requireDomainError(t, err, http.StatusForbidden, "node_role_required")
	_, err = repo.ActOnRecordNode(ctx, qaOne, project.ID, item.ID, "verify", store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, qaOne, project.ID, item.ID, "verify"), Attempt: verify.Attempt,
		Action: "confirm", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"提前提交的验证记录"`)}})
	requireDomainError(t, err, http.StatusBadRequest, "node_values_requires_completion")

	newDraft, err := definitionFixtureDraft(ctx, repo, actor, space.ID)
	must(t, err)
	newDraft.Workflows[0].NodeFlow.Nodes[4].Name = "新版交付节点"
	newDraft.Workflows[0].Statuses[2].ID = "released-v2"
	newDraft.Workflows[0].NodeFlow.CompletedStatusID = "released-v2"
	v2 := publish(newDraft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, actor, project.ID, 1, v2.Revision)
	must(t, err)
	newItem, err := createRecordForTest(repo, ctx, actor, project.ID, input, "node-flow-v2-item")
	must(t, err)
	newFlow, err := repo.RecordNodeFlow(ctx, actor, project.ID, newItem.ID)
	must(t, err)
	if newFlow.NodeFlow.CompletedStatusID != "released-v2" ||
		newFlow.NodeFlow.Nodes[4].Name != "新版交付节点" {
		t.Fatalf("new record did not use adopted node definitions: %+v", newFlow)
	}

	beforeVote := flow
	vote := store.RecordNodeActionInput{Revision: firstReviewerNode.ActionRevision, Attempt: verify.Attempt, Action: "confirm"}
	type nodeOutcome struct {
		flow store.RecordNodeFlow
		err  error
	}
	votes := make(chan nodeOutcome, 2)
	for range 2 {
		go func() {
			updated, err := repo.ActOnRecordNode(ctx, qaOne, project.ID, item.ID, "verify", vote)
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
	lastReviewerFlow, err := repo.RecordNodeFlow(ctx, qaTwo, project.ID, item.ID)
	must(t, err)
	lastReviewerNode := requireNodeState(t, lastReviewerFlow, "verify", "active")
	if !lastReviewerNode.CanSubmit || !lastReviewerNode.SubmissionRevision.Valid() || !slices.Equal(lastReviewerNode.SubmitFieldIDs, firstReviewerNode.SubmitFieldIDs) {
		t.Fatalf("form admission depended on the order of the votes: %+v", lastReviewerNode)
	}
	vote.Revision = nodeActionFixtureRevision(t, repo, qaOne, project.ID, item.ID, "verify")
	_, err = repo.ActOnRecordNode(ctx, qaOne, project.ID, item.ID, "verify", vote)
	requireDomainError(t, err, http.StatusConflict, "node_already_confirmed")

	confirm := func(principal store.Principal, nodeID string, values map[string]json.RawMessage) {
		t.Helper()
		current := requireNodeState(t, flow, nodeID, "active")
		updated, err := repo.ActOnRecordNode(ctx, principal, project.ID, item.ID, nodeID,
			store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, principal, project.ID, item.ID, nodeID), Attempt: current.Attempt, Action: "confirm", Values: values})
		must(t, err)
		if updated.Revision != flow.Revision+1 {
			t.Fatalf("node command did not advance one revision: %+v", updated)
		}
		flow = updated
	}
	confirm(developer, "build", nil)
	requireNodeState(t, flow, "ship", "inactive")
	_, err = repo.ActOnRecordNode(ctx, qaTwo, project.ID, item.ID, "verify", store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, qaTwo, project.ID, item.ID, "verify"), Attempt: verify.Attempt, Action: "confirm"})
	requireStatus(t, err, http.StatusBadRequest)
	confirm(qaTwo, "verify", map[string]json.RawMessage{"evidence": json.RawMessage(`"第二位验证人"`)})
	ship := requireNodeState(t, flow, "ship", "active")
	ownerFlow, err = repo.RecordNodeFlow(ctx, actor, project.ID, item.ID)
	must(t, err)
	ownerShip := requireNodeState(t, ownerFlow, "ship", "active")
	if !slices.Equal(ownerShip.ReturnTargetNodeIDs, []string{"intake"}) {
		t.Fatalf("only completed upstream targets should be offered: %+v", ownerShip)
	}
	if flow.NodeFlow.CompletedStatusID != "released" {
		t.Fatalf("in-flight record adopted a newer node definition: %+v", flow)
	}
	returnInput := store.RecordNodeActionInput{Revision: ownerShip.ActionRevision, Attempt: ship.Attempt, Action: "return", TargetNodeID: "quick", Reason: "应改走快速验证"}
	_, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "ship", returnInput)
	requireDomainError(t, err, http.StatusConflict, "invalid_node_return")
	returnInput.TargetNodeID, returnInput.Reason = "intake", " "
	_, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "ship", returnInput)
	requireStatus(t, err, http.StatusBadRequest)
	returnInput.Reason = "修改验证范围"
	flow, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "ship", returnInput)
	must(t, err)
	intake := requireNodeState(t, flow, "intake", "active")
	if intake.Attempt != 2 || flow.Status != "draft" {
		t.Fatalf("return to start did not produce a new attempt and reset aggregate status: %+v", flow)
	}
	oldVerification := requireNodeAttempt(t, flow, "verify", 1)
	returnedShip := requireNodeAttempt(t, flow, "ship", ship.Attempt)
	if oldVerification.InvalidatedAt == nil || len(oldVerification.Votes) != 2 ||
		!slices.ContainsFunc(oldVerification.Votes, func(vote store.RecordNodeVote) bool { return vote.MemberID == qaOne.MemberID }) ||
		!slices.ContainsFunc(oldVerification.Votes, func(vote store.RecordNodeVote) bool { return vote.MemberID == qaTwo.MemberID }) ||
		returnedShip.ReturnTargetNodeID != "intake" || returnedShip.ReturnReason != returnInput.Reason || returnedShip.ReturningMemberID != actor.MemberID {
		t.Fatalf("return erased prior votes or its reason/actor: verify=%+v ship=%+v", oldVerification, returnedShip)
	}
	_, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, actor, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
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
	workspace, err := readWorkItemWorkspace(repo, ctx, actor, project.ID)
	must(t, err)
	index := slices.IndexFunc(workspace.Records, func(record store.Record) bool { return record.ID == item.ID })
	if index < 0 || workspace.Records[index].Status != flow.Status || workspace.Records[index].Revision != flow.Revision ||
		string(workspace.Records[index].Values["extended"]) != "false" {
		t.Fatalf("node execution diverged from the work-item projection: %+v", workspace.Records)
	}
	t.Run("revoked votes stay historical and current voters can finalize", func(t *testing.T) {
		exerciseNodeVoteRevocation(t, db, repo, actor, qaOne, qaTwo, project.ID, newItem.ID)
	})
	t.Run("bounded history keeps the old parallel branch and attempt counters", func(t *testing.T) {
		exerciseBoundedNodeHistory(t, db, repo, actor)
	})
	t.Run("template tasks require completed predecessors before confirmation", func(t *testing.T) {
		exerciseNodeTaskPredecessors(t, repo, actor, project.ID, newItem.ID)
	})
}

func requireNodeState(t *testing.T, flow store.RecordNodeFlow, nodeID, expected string) store.RecordNode {
	t.Helper()
	index := slices.IndexFunc(flow.Nodes, func(item store.RecordNode) bool { return item.NodeID == nodeID })
	if index < 0 || flow.Nodes[index].State != expected {
		t.Fatalf("expected node %s to be %s, got %+v", nodeID, expected, flow.Nodes)
	}
	return flow.Nodes[index]
}

func requireNodeAttempt(t *testing.T, flow store.RecordNodeFlow, nodeID string, attempt int) store.RecordNodeAttempt {
	t.Helper()
	index := slices.IndexFunc(flow.Attempts, func(item store.RecordNodeAttempt) bool { return item.NodeID == nodeID && item.Attempt == attempt })
	if index < 0 {
		t.Fatalf("expected attempt %d of node %s, got %+v", attempt, nodeID, flow.Attempts)
	}
	return flow.Attempts[index]
}

func exerciseNodeVoteRevocation(t *testing.T, db *sql.DB, repo *store.Store, owner, first, second store.Principal, projectID, recordID string) {
	t.Helper()
	ctx := t.Context()
	flow, err := repo.RecordNodeFlow(ctx, owner, projectID, recordID)
	must(t, err)
	flow, err = repo.ActOnRecordNode(ctx, owner, projectID, recordID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, owner, projectID, recordID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	vote := store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, first, projectID, recordID, "verify"), Attempt: 1, Action: "confirm"}
	flow, err = repo.ActOnRecordNode(ctx, first, projectID, recordID, "verify", vote)
	must(t, err)
	confirmedRevision := flow.Revision
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), projectID, first.MemberID, "viewer")
	must(t, err)
	flow, err = repo.RecordNodeFlow(ctx, owner, projectID, recordID)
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
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), projectID, first.MemberID, "editor")
	must(t, err)
	vote.Revision = nodeActionFixtureRevision(t, repo, first, projectID, recordID, "verify")
	flow, err = repo.ActOnRecordNode(ctx, first, projectID, recordID, "verify", vote)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), projectID, second.MemberID, "viewer")
	must(t, err)
	vote.Revision = nodeActionFixtureRevision(t, repo, first, projectID, recordID, "verify")
	vote.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"剩余验证人完成会签"`)}
	flow, err = repo.ActOnRecordNode(ctx, first, projectID, recordID, "verify", vote)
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

func exerciseBoundedNodeHistory(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "长节点历史验证空间")
	must(t, err)
	input := nodeFlowConfiguration()
	graph := input.Workflows[0].NodeFlow
	graph.Nodes[2].Completion = "any"
	graph.Nodes[3].ReturnToNodeIDs = []string{"verify"}
	graph.Nodes[4].ReturnToNodeIDs = nil
	graph.Edges = []store.ProjectNodeEdge{
		{From: "intake", To: "build"}, {From: "intake", To: "verify"}, {From: "verify", To: "quick"},
		{From: "build", To: "ship"}, {From: "quick", To: "ship"},
	}
	draft, err := saveDefinitionFixtureDraft(ctx, repo, actor, space.ID, input)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, actor, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, actor, store.CreateProjectInput{
		Name: "长节点历史验证项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	item, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "长时运行的并行分支",
		RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "developer": {actor.MemberID}, "qa": {actor.MemberID}},
	}, "large-node-history-item")
	must(t, err)
	assertNodeLedgerConstraints(t, db, actor.TenantID, project.ID, item.ID)
	flow, err := repo.RecordNodeFlow(ctx, actor, project.ID, item.ID)
	must(t, err)
	act := func(nodeID string, command store.RecordNodeActionInput) {
		t.Helper()
		active := requireNodeState(t, flow, nodeID, "active")
		command.Revision, command.Attempt = active.ActionRevision, active.Attempt
		flow, err = repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, nodeID, command)
		must(t, err)
	}
	act("intake", store.RecordNodeActionInput{Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")}})
	verify := store.RecordNodeActionInput{Action: "confirm", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"验证记录"`)}}
	const returns = 52
	for i := 1; i <= returns; i++ {
		act("verify", verify)
		if quick := requireNodeState(t, flow, "quick", "active"); quick.Attempt != i {
			t.Fatalf("expected quick check attempt %d, got %d", i, quick.Attempt)
		}
		act("quick", store.RecordNodeActionInput{Action: "return", TargetNodeID: "verify", Reason: "再验证一次"})
	}
	flow, err = repo.RecordNodeFlow(ctx, actor, project.ID, item.ID)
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
	act("quick", store.RecordNodeActionInput{Action: "confirm"})
	requireNodeState(t, flow, "ship", "inactive")
	act("build", store.RecordNodeActionInput{Action: "confirm"})
	act("ship", store.RecordNodeActionInput{Action: "confirm"})
	if flow.State != "completed" || flow.Status != graph.CompletedStatusID {
		t.Fatalf("old parallel branch could not complete its join: %s/%s", flow.State, flow.Status)
	}
}

func exerciseNodeTaskPredecessors(t *testing.T, repo *store.Store, actor store.Principal, projectID, parentID string) {
	t.Helper()
	ctx := t.Context()
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), projectID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{{ID: "node-steps", Name: "节点任务模板", ParentTypeID: "delivery",
		Items: []store.TaskTemplateItem{
			{ID: "prepare", TypeID: "step", Title: "准备"},
			{ID: "deliver", TypeID: "step", Title: "提交", DependsOn: []string{"prepare"}},
		}}}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(actor), projectID, projectContent(config))
	must(t, err)
	application, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, actor, projectID, parentID, "node-steps", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(application.Items) != 2 || application.Items[1].WorkflowID != "step-flow" ||
		!slices.Equal(application.Items[1].PredecessorIDs, []string{application.Items[0].ID}) {
		t.Fatalf("template tasks lost node workflow or predecessor links: %+v", application.Items)
	}
	for i, item := range application.Items {
		application.Items[i], err = updateRecordForTest(repo, ctx, actor, projectID, item.ID, store.UpdateRecordInput{
			Revision: item.Revision, RoleAssignments: map[string][]string{"lead": {actor.MemberID}},
		})
		must(t, err)
	}
	predecessor, successor := application.Items[0], application.Items[1]
	confirm := func(item store.Record) (store.RecordNodeFlow, error) {
		return repo.ActOnRecordNode(ctx, actor, projectID, item.ID, "approve", store.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo, actor, projectID, item.ID, "approve"), Attempt: 1, Action: "confirm",
		})
	}
	_, err = confirm(successor)
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	blocked, err := repo.RecordNodeFlow(ctx, actor, projectID, successor.ID)
	must(t, err)
	asserted := requireNodeState(t, blocked, "approve", "active")
	if blocked.Revision != successor.Revision || len(asserted.ConfirmedMemberIDs) != 0 {
		t.Fatalf("blocked node confirmation changed task revision or votes: %+v", blocked)
	}
	for _, item := range []store.Record{predecessor, successor} {
		finished, err := confirm(item)
		must(t, err)
		if finished.State != "completed" || finished.Status != "released" {
			t.Fatalf("eligible dependent task could not complete: %+v", finished)
		}
	}
}

func assertNodeActionRollback(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal, projectID string, before store.RecordNodeFlow, command store.RecordNodeActionInput) {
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
	_, actionErr := repo.ActOnRecordNode(ctx, actor, projectID, before.RecordID, "intake", command)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_node_flow_event`)
	must(t, err)
	if actionErr == nil {
		t.Fatal("node command did not roll back when outbox insertion failed")
	}
	after, err := repo.RecordNodeFlow(ctx, actor, projectID, before.RecordID)
	must(t, err)
	var valueWritten bool
	must(t, db.QueryRowContext(ctx, `SELECT attributes ? 'extended' FROM records WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		actor.TenantID, projectID, before.RecordID).Scan(&valueWritten))
	if !reflect.DeepEqual(before, after) || events() != beforeEvents || valueWritten {
		t.Fatalf("failed node action left state, form values or an event: before=%+v after=%+v", before, after)
	}
}
