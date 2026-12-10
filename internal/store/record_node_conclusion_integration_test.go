package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func reviewConclusionConfiguration() store.ProjectDefinition {
	configuration := nodeFlowConfiguration()
	flow := configuration.Workflows[0].NodeFlow
	percent := 50
	conclusion := &store.ProjectNodeConclusion{
		Options: []store.ProjectNodeConclusionOption{
			{ID: "go", Name: "Go", Outcome: store.NodeConclusionPassed},
			{ID: "risk", Name: "Go with risk", Outcome: store.NodeConclusionPassed},
			{ID: "nogo", Name: "Not go", Outcome: store.NodeConclusionFailed},
		},
		Comment: store.NodeConclusionCommentOptional,
		Overall: store.NodeConclusionOverallRule,
		Rules: []store.ProjectNodeConclusionRule{{OptionID: "nogo", WhenOptionIDs: []string{"nogo"},
			Comparison: store.NodeConclusionMoreThan, Percent: &percent}},
		FallbackOptionID: "go",
		RequirePass:      true,
	}
	// The countersigned verification node becomes a three-person review.
	flow.Nodes[2].Conclusion = conclusion
	return configuration
}

func TestRecordNodeConclusionsOnPostgres(t *testing.T) {
	const firstComment, revisedComment = "接口契约未评审", "补充契约评审后有条件通过"
	const failedComment = "事务回滚时不得保存的意见"
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "review-admin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "评审结论空间")
	must(t, err)

	invalid := reviewConclusionConfiguration()
	invalid.Workflows[0].NodeFlow.Nodes[2].Conclusion.FallbackOptionID = "later"
	_, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_node_conclusion")

	draft, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, reviewConclusionConfiguration())
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "评审结论项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	zhou := store.Principal{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "review-zhou"}
	chen := store.Principal{TenantID: admin.TenantID, MemberID: "chen", RequestID: "review-chen"}
	lin := store.Principal{TenantID: admin.TenantID, MemberID: "lin", RequestID: "review-lin"}
	for _, member := range []store.Principal{zhou, chen, lin} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "需求评审",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {lin.MemberID}, "qa": {zhou.MemberID, chen.MemberID, lin.MemberID}}}, "")
	must(t, err)
	flow, err := repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")}})
	must(t, err)
	verify := requireNodeState(t, flow, "verify", "active")
	act := func(actor store.Principal, input store.RecordNodeActionInput) (store.RecordNodeFlow, error) {
		input.Revision, input.Attempt = nodeActionFixtureRevision(t, repo, actor, project.ID, item.ID, "verify"), verify.Attempt
		if input.Action == "" {
			input.Action = "confirm"
		}
		return repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, "verify", input)
	}

	if _, err := act(zhou, store.RecordNodeActionInput{}); err == nil {
		t.Fatal("a review vote without a conclusion was accepted")
	} else {
		requireDomainError(t, err, http.StatusBadRequest, "node_conclusion_required")
	}
	zhouFlow, err := repo.RecordNodeFlow(ctx, zhou, project.ID, item.ID)
	must(t, err)
	if node := requireNodeState(t, zhouFlow, "verify", "active"); !node.CanSubmit || !node.ConclusionRequired || !node.SubmissionRevision.Valid() {
		t.Fatalf("first reviewer capabilities = %+v", node)
	}

	flow, err = act(zhou, store.RecordNodeActionInput{ConclusionID: "nogo", Comment: " \t" + firstComment + "\n"})
	must(t, err)
	flow, err = act(chen, store.RecordNodeActionInput{ConclusionID: "go"})
	must(t, err)
	linFlow, err := repo.RecordNodeFlow(ctx, lin, project.ID, item.ID)
	must(t, err)
	linNode := requireNodeState(t, linFlow, "verify", "active")
	if !linNode.CanSubmit || !linNode.ConclusionRequired || !linNode.SubmissionRevision.Valid() {
		t.Fatalf("final reviewer capabilities = %+v", linNode)
	}

	// Two of three reviewers fail the review, so the node stays active and rejects the completion form.
	_, err = act(lin, store.RecordNodeActionInput{ConclusionID: "nogo", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"x"`)}})
	requireDomainError(t, err, http.StatusBadRequest, "node_values_requires_completion")
	flow, err = act(lin, store.RecordNodeActionInput{ConclusionID: "nogo"})
	must(t, err)
	blocked := requireNodeState(t, flow, "verify", "active")
	if blocked.Conclusion == nil || !blocked.Conclusion.Blocked || blocked.Conclusion.OptionID != "nogo" ||
		blocked.Conclusion.Source != store.NodeConclusionSourceRule || len(blocked.ConfirmedMemberIDs) != 3 {
		t.Fatalf("failed review = %+v", blocked)
	}
	attempt := requireNodeAttempt(t, flow, "verify", verify.Attempt)
	if comment := attempt.Votes[0]; comment.ConclusionID != "nogo" || comment.Comment != firstComment {
		t.Fatalf("first vote = %+v", comment)
	}
	_, err = act(lin, store.RecordNodeActionInput{ConclusionID: "nogo"})
	requireDomainError(t, err, http.StatusConflict, "node_conclusion_unchanged")

	// After the contract review, zhou revises their conclusion and the countersign completes.
	zhouFlow, err = repo.RecordNodeFlow(ctx, zhou, project.ID, item.ID)
	must(t, err)
	if node := requireNodeState(t, zhouFlow, "verify", "active"); !node.CanSubmit || !node.ConclusionRequired || !node.SubmissionRevision.Valid() {
		t.Fatalf("revising reviewer capabilities = %+v", node)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT block_revised_opinion_fixture
		CHECK (event_type <> 'work_item.node_confirmed' OR payload#>>'{data,conclusionRevised}' IS DISTINCT FROM 'true') NOT VALID`)
	must(t, err)
	_, rejected := act(zhou, store.RecordNodeActionInput{ConclusionID: "risk", Comment: failedComment,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"事务失败"`)}})
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT block_revised_opinion_fixture`)
	must(t, err)
	if rejected == nil {
		t.Fatal("a rejected outbox write committed the review opinion")
	}
	stillBlocked, err := repo.RecordNodeFlow(ctx, zhou, project.ID, item.ID)
	must(t, err)
	if previous := requireNodeAttempt(t, stillBlocked, "verify", verify.Attempt).Votes[0]; stillBlocked.Revision != flow.Revision ||
		previous.ConclusionID != "nogo" || previous.Comment != firstComment {
		t.Fatalf("failed mutation changed the stored opinion: %+v", previous)
	}
	flow, err = act(zhou, store.RecordNodeActionInput{ConclusionID: "risk", Comment: "  " + revisedComment + "\t ",
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"评审纪要"`)}})
	must(t, err)
	completed := requireNodeState(t, flow, "verify", "completed")
	if completed.Conclusion == nil || completed.Conclusion.OptionID != "go" || completed.Conclusion.Outcome != store.NodeConclusionPassed ||
		completed.Conclusion.Blocked || completed.Conclusion.DecidedByMemberID != zhou.MemberID {
		t.Fatalf("completed review = %+v", completed.Conclusion)
	}
	// The ship node also waits for the parallel build branch.
	requireNodeState(t, flow, "ship", "inactive")

	type event struct {
		kind    string
		details map[string]any
		changes []store.RecordHistoryChange
	}
	rows, err := db.QueryContext(ctx, `SELECT a.event_type, a.details, COALESCE(a.private_changes, '[]'::jsonb), o.payload, o.customer_payload
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id, a.project_id, a.resource_id) = ($1, $2, $3) AND a.details->>'nodeId' = 'verify'
		AND a.event_type IN ('work_item.node_confirmed', 'work_item.node_completed') ORDER BY a.occurred_at, a.id`,
		admin.TenantID, project.ID, item.ID)
	must(t, err)
	defer rows.Close()
	var events []event
	for rows.Next() {
		var item event
		var rawDetails, rawHistory, payload, customerPayload []byte
		must(t, rows.Scan(&item.kind, &rawDetails, &rawHistory, &payload, &customerPayload))
		must(t, json.Unmarshal(rawDetails, &item.details))
		must(t, json.Unmarshal(rawHistory, &item.changes))
		if len(customerPayload) == 0 {
			t.Fatalf("expected a customer projection for %s", item.kind)
		}
		for _, body := range [][]byte{rawDetails, payload, customerPayload} {
			for _, value := range []string{`"node_review_opinion"`, `"comment"`, firstComment, revisedComment, failedComment} {
				if bytes.Contains(body, []byte(value)) {
					t.Fatalf("private opinion leaked into %s: %s", item.kind, body)
				}
			}
		}
		events = append(events, item)
	}
	must(t, rows.Err())
	if len(events) != 5 {
		t.Fatalf("review events = %+v", events)
	}
	if blockedVote := events[2].details; blockedVote["conclusionId"] != "nogo" || blockedVote["conclusionBlocked"] != true || blockedVote["completed"] != false {
		t.Fatalf("blocked vote event = %+v", blockedVote)
	}
	if revised := events[3].details; revised["conclusionRevised"] != true || revised["completed"] != true {
		t.Fatalf("revised vote event = %+v", revised)
	}
	finished := events[4]
	if finished.kind != "work_item.node_completed" || finished.details["conclusionId"] != "go" ||
		finished.details["conclusionOutcome"] != "passed" || finished.details["conclusionSource"] != "rule" {
		t.Fatalf("completion event = %+v", finished)
	}
	type opinion struct {
		ConclusionID string `json:"conclusionId"`
		Comment      string `json:"comment"`
	}
	for index, want := range []opinion{{"nogo", firstComment}, {"go", ""}, {"nogo", ""}, {"risk", revisedComment}} {
		event := events[index]
		if event.kind != "work_item.node_confirmed" || len(event.changes) != 1 || event.changes[0].Field != "node_review_opinion" {
			t.Fatalf("confirmation did not record exactly one private opinion: %+v", event)
		}
		change := event.changes[0]
		var before *opinion
		var after opinion
		must(t, json.Unmarshal(change.Before, &before))
		must(t, json.Unmarshal(change.After, &after))
		if (index < 3 && before != nil) || (index == 3 && (before == nil || *before != (opinion{"nogo", firstComment}))) || after != want {
			t.Fatalf("confirmation %d history = %s → %s", index, change.Before, change.After)
		}
	}
	if slices.ContainsFunc(finished.changes, func(change store.RecordHistoryChange) bool { return change.Field == "node_review_opinion" }) {
		t.Fatalf("completion duplicated the private confirmation: %+v", finished.changes)
	}
	for _, reader := range []struct {
		actor store.Principal
		want  int
	}{{admin, 4}, {zhou, 2}, {chen, 1}} {
		history, err := readWorkItemRecordHistory(repo, ctx, reader.actor, project.ID, item.ID, store.RecordPageQuery{Limit: 100})
		must(t, err)
		visible := 0
		var formPreserved bool
		for _, entry := range history.Items {
			if entry.Type == "work_item.node_confirmed" && reader.actor.MemberID != admin.MemberID && entry.Actor.ID != reader.actor.MemberID {
				var data map[string]any
				must(t, json.Unmarshal(entry.Data, &data))
				if _, leaked := data["conclusionId"]; leaked {
					t.Fatalf("member %s received %s's conclusionId in node_confirmed history: %s", reader.actor.MemberID, entry.Actor.ID, entry.Data)
				}
				if _, leaked := data["conclusionRevised"]; leaked {
					t.Fatalf("member %s received %s's conclusionRevised in node_confirmed history: %s", reader.actor.MemberID, entry.Actor.ID, entry.Data)
				}
			}
			for _, change := range entry.Changes {
				if change.Field == "node_review_opinion" {
					visible++
					if reader.actor.MemberID != admin.MemberID && entry.Actor.ID != reader.actor.MemberID {
						t.Fatalf("member %s received %s's opinion", reader.actor.MemberID, entry.Actor.ID)
					}
				}
				if change.FieldID == "evidence" && string(change.After) == `"评审纪要"` {
					formPreserved = true
				}
			}
		}
		if visible != reader.want || !formPreserved {
			t.Fatalf("unexpected history for %s: review opinions=%d, form change=%t", reader.actor.MemberID, visible, formPreserved)
		}
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, zhou.MemberID))
	if _, err := readWorkItemRecordHistory(repo, ctx, zhou, project.ID, item.ID, store.RecordPageQuery{}); err == nil {
		t.Fatal("former project member retained private opinion history access")
	}
}

// A node resource carries an independent review: the final owner picks the overall conclusion,
// a business line super administrator can override it, and batch confirmation is refused.
func TestRecordNodeConclusionResourceOverrideAndBatchOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "review-owner"}
	lin := store.Principal{TenantID: owner.TenantID, MemberID: "lin", RequestID: "review-lin"}
	chen := store.Principal{TenantID: owner.TenantID, MemberID: "chen", RequestID: "review-chen"}
	delegate := store.Principal{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "review-delegate"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "评审资源空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "review", Name: "评审", Active: true}}})
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLineNodeGrants(ctx, definitionActorForTest(owner), space.ID, "review", definitionfixture.ReplaceBusinessLineNodeGrantsInput{
		Grants: []definitionfixture.BusinessLineNodeGrant{{MemberID: delegate.MemberID, Role: "super_admin"}}})
	must(t, err)

	conclusion := &store.ProjectNodeConclusion{
		Options: []store.ProjectNodeConclusionOption{
			{ID: "go", Name: "通过", Outcome: store.NodeConclusionPassed},
			{ID: "risk", Name: "有风险通过", Outcome: store.NodeConclusionPassed},
			{ID: "nogo", Name: "不通过", Outcome: store.NodeConclusionFailed},
		},
		Comment: store.NodeConclusionCommentRequired, Overall: store.NodeConclusionOverallIndependent, RequirePass: true,
	}
	config := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{{ID: "requirement", Key: "requirement", Name: "需求", RoleIDs: []string{"lead", "qa"},
			WorkflowIDs: []string{"review-flow"}, DefaultWorkflowID: "review-flow"}},
		Roles: []store.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}, {ID: "qa", Key: "qa", Name: "评审人", Multiple: true}},
		NodeResources: []store.ProjectNodeResource{{ID: "tech-review", Key: "tech-review", Name: "技术评审",
			Completion: "all", RoleIDs: []string{"qa"}, Conclusion: conclusion}},
		Workflows: []store.ProjectWorkflow{{ID: "review-flow", Key: "review-flow", Name: "需求评审", InitialStatusID: "draft",
			Statuses: []store.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"},
				{ID: "active", Name: "评审中", Category: "in_progress"}, {ID: "done", Name: "已评审", Category: "done"}},
			NodeFlow: &store.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []store.ProjectWorkflowNode{
					{ID: "prepare", Name: "准备材料", Completion: "any", RoleIDs: []string{"lead"}},
					{ID: "review", Name: "技术评审", ResourceID: "tech-review", ReturnToNodeIDs: []string{"prepare"}},
				},
				Edges: []store.ProjectNodeEdge{{From: "prepare", To: "review"}},
			}}},
	}
	release := publishDefinitionFixture(t, repo, owner, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "评审资源项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{lin, chen, delegate} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	start := func(title string) store.RecordNodeFlow {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: title, BusinessLineID: "review",
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {lin.MemberID, chen.MemberID}}}, "")
		must(t, err)
		flow, err := repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "prepare", store.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo, owner, project.ID, item.ID, "prepare"), Attempt: 1, Action: "confirm"})
		must(t, err)
		return flow
	}
	act := func(actor store.Principal, flow store.RecordNodeFlow, input store.RecordNodeActionInput) (store.RecordNodeFlow, error) {
		input.Revision = nodeActionFixtureRevision(t, repo, actor, project.ID, flow.RecordID, "review")
		input.Attempt = requireNodeState(t, flow, "review", "active").Attempt
		if input.Action == "" {
			input.Action = "confirm"
		}
		return repo.ActOnRecordNode(ctx, actor, project.ID, flow.RecordID, "review", input)
	}

	independent := start("独立填写整体结论")
	if pinned := independent.NodeFlow.Nodes[1].Conclusion; pinned == nil || pinned.Overall != store.NodeConclusionOverallIndependent {
		t.Fatalf("resource conclusion was not pinned on its node: %+v", independent.NodeFlow.Nodes[1])
	}
	_, err = act(lin, independent, store.RecordNodeActionInput{ConclusionID: "go"})
	requireDomainError(t, err, http.StatusBadRequest, "node_conclusion_comment_required")
	_, err = act(lin, independent, store.RecordNodeActionInput{ConclusionID: "go", Comment: " \n\t　"})
	requireDomainError(t, err, http.StatusBadRequest, "node_conclusion_comment_required")
	independent, err = act(lin, independent, store.RecordNodeActionInput{ConclusionID: "go", Comment: "方案可行"})
	must(t, err)
	chenFlow, err := repo.RecordNodeFlow(ctx, chen, project.ID, independent.RecordID)
	must(t, err)
	if node := requireNodeState(t, chenFlow, "review", "active"); !node.CanSubmit || !node.ConclusionRequired || !node.SubmissionRevision.Valid() {
		t.Fatalf("final independent reviewer capabilities = %+v", node)
	}
	_, err = act(chen, independent, store.RecordNodeActionInput{ConclusionID: "go", Comment: "同意"})
	requireDomainError(t, err, http.StatusBadRequest, "node_overall_conclusion_required")
	independent, err = act(chen, independent, store.RecordNodeActionInput{ConclusionID: "go", Comment: "同意", OverallConclusionID: "risk"})
	must(t, err)
	if done := requireNodeState(t, independent, "review", "completed"); done.Conclusion == nil || done.Conclusion.OptionID != "risk" ||
		done.Conclusion.Source != store.NodeConclusionSourceIndependent {
		t.Fatalf("independent review conclusion = %+v", done.Conclusion)
	}

	overridden := start("代确认整体结论")
	_, err = act(delegate, overridden, store.RecordNodeActionInput{Action: "override_confirm", Reason: "评审会已线下结论"})
	requireDomainError(t, err, http.StatusBadRequest, "node_overall_conclusion_required")
	overridden, err = act(delegate, overridden, store.RecordNodeActionInput{Action: "override_confirm", Reason: "评审会已线下结论",
		OverallConclusionID: "nogo"})
	must(t, err)
	if done := requireNodeState(t, overridden, "review", "completed"); done.Conclusion == nil || done.Conclusion.Source != store.NodeConclusionSourceOverride ||
		done.Conclusion.Outcome != store.NodeConclusionFailed || done.Conclusion.Blocked {
		t.Fatalf("override conclusion = %+v", done.Conclusion)
	}
	for _, reader := range []struct {
		actor   store.Principal
		changes int
	}{{owner, 1}, {delegate, 1}, {lin, 0}} {
		page, err := readWorkItemRecordHistory(repo, ctx, reader.actor, project.ID, overridden.RecordID, store.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(page.Items, func(entry store.RecordHistoryEntry) bool {
			return entry.Type == "work_item.node_confirmation_overridden"
		})
		if index < 0 || len(page.Items[index].Changes) != reader.changes {
			t.Fatalf("unexpected override history for %s: %+v", reader.actor.MemberID, page.Items)
		}
		if reader.changes == 1 {
			change := page.Items[index].Changes[0]
			if change.Field != "node_confirmation_override_reason" || string(change.After) != `"评审会已线下结论"` {
				t.Fatalf("override reason changed or was recorded as a personal opinion: %+v", change)
			}
		}
	}

	returned := start("退回后重新评审")
	projectConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	preview, err := repo.PreviewNativeRecordBatchNodeActions(ctx, lin, project.ID, store.RecordBatchNodeActionInput{
		ExpectedConfigRevision: projectConfig.Revision, Items: []store.RecordBatchNodeActionItem{{ID: returned.RecordID, NodeID: "review",
			RecordNodeActionInput: store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, lin, project.ID, returned.RecordID, "review"), Action: "confirm",
				Attempt: requireNodeState(t, returned, "review", "active").Attempt, ConclusionID: "go", Comment: "批量"}}}})
	must(t, err)
	if preview.CanApply || len(preview.Items) != 1 || preview.Items[0].Code != "node_conclusion_batch_unsupported" {
		t.Fatalf("batch review preview = %+v", preview)
	}
	returned, err = act(lin, returned, store.RecordNodeActionInput{ConclusionID: "nogo", Comment: "缺少容量评估"})
	must(t, err)
	_, err = act(lin, returned, store.RecordNodeActionInput{Action: "return", TargetNodeID: "prepare", Reason: "补充容量评估", ConclusionID: "nogo"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_return")
	returned, err = act(lin, returned, store.RecordNodeActionInput{Action: "return", TargetNodeID: "prepare", Reason: "补充容量评估"})
	must(t, err)
	first := requireNodeAttempt(t, returned, "review", 1)
	if first.InvalidatedAt == nil || len(first.Votes) != 1 || first.Votes[0].ConclusionID != "nogo" || first.Conclusion != nil {
		t.Fatalf("returned review attempt = %+v", first)
	}
	returned, err = repo.ActOnRecordNode(ctx, owner, project.ID, returned.RecordID, "prepare", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, owner, project.ID, returned.RecordID, "prepare"), Attempt: requireNodeState(t, returned, "prepare", "active").Attempt, Action: "confirm"})
	must(t, err)
	if again := requireNodeState(t, returned, "review", "active"); again.Attempt != 2 || again.Conclusion != nil || len(again.ConfirmedMemberIDs) != 0 {
		t.Fatalf("second review round = %+v", again)
	}
}
