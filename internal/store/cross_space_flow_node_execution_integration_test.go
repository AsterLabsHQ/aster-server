package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/reviewfixture"
)

func TestCrossSpaceFlowNodeExecutionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	const direction = store.CrossSpaceSyncSourceToTarget
	const automaticID = "auto-check"
	createProject := func(name string, config store.ProjectDefinition) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name+"空间")
		must(t, err)
		config.Revision = 1
		release := publishDefinitionFixture(t, repo, owner, space.ID, config)
		project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project
	}
	sourceConfig := sampleProjectDefinition()
	sourceConfig.Workflows[0].Transitions = append(sourceConfig.Workflows[0].Transitions, store.ProjectWorkflowTransition{From: "closed", To: "open"})
	source := createProject("自动节点触发来源", sourceConfig)
	config := sampleProjectDefinition()
	config.Relations = append(config.Relations, store.Relation{ID: "review-issues", Name: "Review issues", ReverseName: "Reviewed work",
		SourceTypeID: "bug", TargetTypeID: "requirement"})
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, "node-flow")
	config.Workflows = append(config.Workflows, store.ProjectWorkflow{ID: "node-flow", Key: "node-flow", Name: "自动接收流程", InitialStatusID: "draft",
		Statuses: []store.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"},
			{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "已完成", Category: "done"}},
		NodeFlow: &store.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []store.ProjectWorkflowNode{{ID: "prepare", Name: "准备", RoleIDs: []string{"qa"}},
				{ID: automaticID, Name: "自动接收", Completion: "automatic",
					Issues: &store.ProjectNodeReviewIssues{TypeID: "requirement", RelationID: "review-issues", BlockCompletion: store.ReviewIssuesBlockOpen}},
				{ID: "verify", Name: "验证前置条件", RoleIDs: []string{"qa"}},
				{ID: "review", Name: "人工复核", RoleIDs: []string{"qa"}, ReturnToNodeIDs: []string{automaticID}}},
			Edges:                []store.ProjectNodeEdge{{From: "prepare", To: automaticID}, {From: "prepare", To: "verify"}, {From: automaticID, To: "review"}},
			ActivityDependencies: []store.ProjectNodeActivityDependency{{TargetNodeID: automaticID, PredecessorNodeID: "verify", Kind: "finish_to_finish"}},
		}})
	target := createProject("自动节点触发接收", config)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "交付联动", ReverseName: "交付来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"node-flow"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []store.CrossSpaceFlowRule{{Name: "自动接收",
			Source: store.CrossSpaceFlowSource{WorkflowID: "regular", Kind: store.CrossSpaceFlowStatusTransition, FromStatusID: "open", ToStatusID: "closed"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: "node-flow", NodeID: automaticID}}},
	})
	must(t, err)
	receiver, err := createRecordForTest(repo, ctx, owner, target.ID, store.CreateRecordInput{TypeID: "bug", Title: "接收项", WorkflowID: "node-flow",
		RoleAssignments: map[string][]string{"qa": {owner.MemberID}}}, "")
	must(t, err)
	createOrigin := func(title string) string {
		t.Helper()
		origin, err := createRecordForTest(repo, ctx, owner, source.ID, store.CreateRecordInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), source.ID, origin.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: receiver.ID,
		})
		must(t, err)
		return origin.ID
	}
	first, second := createOrigin("来源一"), createOrigin("来源二")
	transition := func(id, status string) int64 {
		t.Helper()
		before, err := readWorkItemRecord(repo, ctx, owner, source.ID, id)
		must(t, err)
		after, err := updateRecordForTest(repo, ctx, owner, source.ID, id, store.UpdateRecordInput{Revision: before.Revision, Status: &status})
		must(t, err)
		return after.Revision
	}
	flow := func() store.RecordNodeFlow {
		t.Helper()
		state, err := repo.RecordNodeFlow(ctx, owner, target.ID, receiver.ID)
		must(t, err)
		return state
	}
	act := func(nodeID, action, returnTo string) {
		t.Helper()
		current := flow()
		node := requireNodeState(t, current, nodeID, "active")
		input := store.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt, Action: action, TargetNodeID: returnTo}
		if returnTo != "" {
			input.Reason = "复核发现需要再次接收"
		}
		_, err := repo.ActOnRecordNode(ctx, owner, target.ID, receiver.ID, nodeID, input)
		must(t, err)
	}
	consume := func(expected bool) {
		t.Helper()
		worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
		must(t, err)
		if worked != expected {
			t.Fatalf("worker processed = %v, want %v", worked, expected)
		}
	}
	assertRun := func(origin string, revision int64, attempt int, expectedStatus, expectedCode string) string {
		t.Helper()
		var id, node, status, code string
		var captured int
		must(t, db.QueryRowContext(ctx, `SELECT id,target_node_id,target_node_attempt,status,code FROM cross_space_sync_jobs
			WHERE (tenant_id,source_project_id,source_record_id,source_revision)=($1,$2,$3,$4)`,
			owner.TenantID, source.ID, origin, revision).Scan(&id, &node, &captured, &status, &code))
		if node != automaticID || captured != attempt || status != expectedStatus || code != expectedCode {
			t.Fatalf("unexpected run %s node=%q attempt=%d %q/%q, want %d %q/%q", id, node, captured, status, code, attempt, expectedStatus, expectedCode)
		}
		return id
	}
	assertAudit := func(jobID string, expectedCompleted, expectedActivated int) {
		t.Helper()
		var completed, activated, other, private int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type='work_item.node_completed'),
			count(*) FILTER (WHERE event_type='work_item.node_activated'),
			count(*) FILTER (WHERE event_type NOT IN ('work_item.node_completed','work_item.node_activated')),
			count(*) FILTER (WHERE private_changes IS NOT NULL OR actor_member_id IS NOT NULL)
			FROM audit_events WHERE (tenant_id,project_id,resource_id,actor_cross_space_sync_job_id)=($1,$2,$3,$4)`,
			owner.TenantID, target.ID, receiver.ID, jobID).Scan(&completed, &activated, &other, &private))
		if completed != expectedCompleted || activated != expectedActivated || other != 0 || private != 0 {
			t.Fatalf("unexpected audit footprint completed=%d activated=%d other=%d private=%d", completed, activated, other, private)
		}
	}

	transition(first, "closed")
	consume(false)
	act("prepare", "confirm", "")
	active := flow()
	auto := requireNodeState(t, active, automaticID, "active")
	if auto.CanSubmit || auto.CanSubmitOverride || len(auto.ReturnTargetNodeIDs) != 0 {
		t.Fatalf("automatic node advertised manual actions: %+v", auto)
	}
	for _, action := range []string{"confirm", "override_confirm"} {
		input := store.RecordNodeActionInput{Revision: unmatchedReviewNodeRevision, Attempt: 1, Action: action}
		if action == "override_confirm" {
			input.Reason = "尝试手工完成"
		}
		_, err := repo.ActOnRecordNode(ctx, owner, target.ID, receiver.ID, automaticID, input)
		requireDomainError(t, err, http.StatusForbidden, "node_automatic_completion_required")
	}
	transition(first, "open")
	blocked := transition(first, "closed")
	consume(true)
	assertAudit(assertRun(first, blocked, 1, "skipped", "target_node_dependency_blocked"), 0, 0)
	if current := flow(); current.Revision != active.Revision {
		t.Fatalf("blocked node changed record revision: %d -> %d", active.Revision, current.Revision)
	}
	act("verify", "confirm", "")
	transition(first, "open")
	applied := transition(first, "closed")
	stale := transition(second, "closed")
	assertRun(first, applied, 1, "pending", "")
	assertRun(second, stale, 1, "pending", "")
	consume(true)
	assertAudit(assertRun(first, applied, 1, "succeeded", "applied"), 1, 1)
	completed := requireNodeState(t, flow(), automaticID, "completed")
	if len(completed.ConfirmedMemberIDs) != 0 {
		t.Fatalf("automatically completed node has fabricated confirmations: %+v", completed)
	}
	act("review", "return", automaticID)
	if reopened := requireNodeState(t, flow(), automaticID, "active"); reopened.Attempt != 2 {
		t.Fatalf("human return did not start a new automatic attempt: %+v", reopened)
	}
	consume(true)
	assertAudit(assertRun(second, stale, 1, "skipped", "target_node_attempt_changed"), 0, 0)
	transition(second, "open")
	fresh := transition(second, "closed")
	consume(true)
	assertAudit(assertRun(second, fresh, 2, "succeeded", "applied"), 1, 1)
	consume(false)

	receiver, err = createRecordForTest(repo, ctx, owner, target.ID, store.CreateRecordInput{TypeID: "bug", Title: "Issue-gated receiver",
		WorkflowID: "node-flow", RoleAssignments: map[string][]string{"qa": {owner.MemberID}}}, "")
	must(t, err)
	origin := createOrigin("Issue-gated origin")
	act("prepare", "confirm", "")
	act("verify", "confirm", "")
	pending := flow()
	issue, err := store.ReviewForTest(repo).RaiseRecordReviewIssue(ctx, owner, target.ID, receiver.ID, automaticID, reviewfixture.RaiseRecordReviewIssueInput{
		Revision: requireNodeState(t, pending, automaticID, "active").RaiseReviewIssueRevision, Attempt: 1, Title: "Fix before receiving",
	})
	must(t, err)
	originalRevision := transition(origin, "closed")
	consume(true)
	job := assertRun(origin, originalRevision, 1, "skipped", "target_review_issues_open")
	requireNodeState(t, flow(), automaticID, "active")
	eventForJob := func() string {
		t.Helper()
		var eventID string
		must(t, db.QueryRowContext(ctx, `SELECT source_event_id FROM cross_space_sync_jobs WHERE (tenant_id,id)=($1,$2)`,
			owner.TenantID, job).Scan(&eventID))
		return eventID
	}
	originalEventID := eventForJob()
	progress, done := "in_progress", "done"
	currentIssue, err := readWorkItemRecord(repo, ctx, owner, target.ID, issue.Issue.RecordID)
	must(t, err)
	working, err := updateRecordForTest(repo, ctx, owner, target.ID, issue.Issue.RecordID, store.UpdateRecordInput{
		Revision: currentIssue.Revision, Status: &progress,
	})
	must(t, err)
	assertRun(origin, originalRevision, 1, "skipped", "target_review_issues_open")
	consume(false)
	_, err = updateRecordForTest(repo, ctx, owner, target.ID, issue.Issue.RecordID, store.UpdateRecordInput{
		Revision: working.Revision, Status: &done,
	})
	must(t, err)
	if resumed := assertRun(origin, originalRevision, 1, "pending", ""); resumed != job {
		t.Fatalf("issue closure replaced action job %s with %s", job, resumed)
	}
	consume(true)
	if resumed := assertRun(origin, originalRevision, 1, "succeeded", "applied"); resumed != job {
		t.Fatalf("original action receipt changed from %s to %s", job, resumed)
	}
	if actual := eventForJob(); originalEventID == "" || actual != originalEventID {
		t.Fatalf("issue closure changed the source event from %q to %q", originalEventID, actual)
	}
	requireNodeState(t, flow(), automaticID, "completed")
	assertAudit(job, 1, 1)
	consume(false)
}
