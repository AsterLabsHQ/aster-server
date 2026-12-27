package crossspace_test

import (
	"net/http"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceFlowNodeExecutionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	nodes := world.Nodes
	reviews := world.Reviews
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const direction = crossspacemodel.CrossSpaceSyncSourceToTarget
	const automaticID = "auto-check"
	createProject := func(name string, config configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name+"空间")
		must(t, err)
		project, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, config)
		must(t, err)
		return project
	}
	sourceConfig := projectfixture.SampleDefinition()
	sourceConfig.Workflows[0].Transitions = append(sourceConfig.Workflows[0].Transitions, configmodel.ProjectWorkflowTransition{From: "closed", To: "open"})
	source := createProject("自动节点触发来源", sourceConfig)
	config := projectfixture.SampleDefinition()
	config.Relations = append(config.Relations, configmodel.Relation{ID: "review-issues", Name: "Review issues", ReverseName: "Reviewed work",
		SourceTypeID: "bug", TargetTypeID: "requirement"})
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, "node-flow")
	config.Workflows = append(config.Workflows, configmodel.ProjectWorkflow{ID: "node-flow", Key: "node-flow", Name: "自动接收流程", InitialStatusID: "draft",
		Statuses: []configmodel.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"},
			{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "已完成", Category: "done"}},
		NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: "prepare", Name: "准备", RoleIDs: []string{"qa"}},
				{ID: automaticID, Name: "自动接收", Completion: "automatic",
					Issues: &configmodel.ProjectNodeReviewIssues{TypeID: "requirement", RelationID: "review-issues", BlockCompletion: configengine.ReviewIssuesBlockOpen}},
				{ID: "verify", Name: "验证前置条件", RoleIDs: []string{"qa"}},
				{ID: "review", Name: "人工复核", RoleIDs: []string{"qa"}, ReturnToNodeIDs: []string{automaticID}}},
			Edges:                []configmodel.ProjectNodeEdge{{From: "prepare", To: automaticID}, {From: "prepare", To: "verify"}, {From: automaticID, To: "review"}},
			ActivityDependencies: []configmodel.ProjectNodeActivityDependency{{TargetNodeID: automaticID, PredecessorNodeID: "verify", Kind: "finish_to_finish"}},
		}})
	target := createProject("自动节点触发接收", config)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付联动", ReverseName: "交付来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"node-flow"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []crossspacemodel.CrossSpaceFlowRule{{Name: "自动接收",
			Source: crossspacemodel.CrossSpaceFlowSource{WorkflowID: "regular", Kind: crossspacemodel.CrossSpaceFlowStatusTransition, FromStatusID: "open", ToStatusID: "closed"},
			Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "node-flow", NodeID: automaticID}}},
	})
	must(t, err)
	receiver, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "接收项", WorkflowID: "node-flow",
		RoleAssignments: map[string][]string{"qa": {owner.MemberID}}}, "")
	must(t, err)
	createOrigin := func(title string) string {
		t.Helper()
		origin, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, origin.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: receiver.ID,
		})
		must(t, err)
		return origin.ID
	}
	first, second := createOrigin("来源一"), createOrigin("来源二")
	transition := func(id, status string) int64 {
		t.Helper()
		before, err := world.WorkItems.Record(ctx, workItemActor(owner), source.ID, id)
		must(t, err)
		after, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, id, workitemtx.UpdateRecordTxInput{Revision: before.Revision, Status: &status})
		must(t, err)
		return after.Revision
	}
	flow := func() workitemmodel.RecordNodeFlow {
		t.Helper()
		state, err := nodes.RecordNodeFlow(ctx, workItemActor(owner), target.ID, receiver.ID)
		must(t, err)
		return state
	}
	act := func(nodeID, action, returnTo string) {
		t.Helper()
		current := flow()
		node := requireNodeState(t, current, nodeID, "active")
		input := workitemmodel.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt, Action: action, TargetNodeID: returnTo}
		if returnTo != "" {
			input.Reason = "复核发现需要再次接收"
		}
		_, err := nodes.ActOnRecordNode(ctx, workItemActor(owner), target.ID, receiver.ID, nodeID, input)
		must(t, err)
	}
	consume := func(expected bool) {
		t.Helper()
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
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
		input := workitemmodel.RecordNodeActionInput{Revision: unmatchedReviewNodeRevision, Attempt: 1, Action: action}
		if action == "override_confirm" {
			input.Reason = "尝试手工完成"
		}
		_, err := nodes.ActOnRecordNode(ctx, workItemActor(owner), target.ID, receiver.ID, automaticID, input)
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

	receiver, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "Issue-gated receiver",
		WorkflowID: "node-flow", RoleAssignments: map[string][]string{"qa": {owner.MemberID}}}, "")
	must(t, err)
	origin := createOrigin("Issue-gated origin")
	act("prepare", "confirm", "")
	act("verify", "confirm", "")
	pending := flow()
	issue, err := reviews.RaiseRecordReviewIssue(ctx, reviewmodel.Actor{Subject: actorSubject(owner)}, target.ID, receiver.ID, automaticID, reviewmodel.RaiseRecordReviewIssueInput{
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
	currentIssue, err := world.WorkItems.Record(ctx, workItemActor(owner), target.ID, issue.Issue.RecordID)
	must(t, err)
	working, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), target.ID, issue.Issue.RecordID, workitemtx.UpdateRecordTxInput{
		Revision: currentIssue.Revision, Status: &progress,
	})
	must(t, err)
	assertRun(origin, originalRevision, 1, "skipped", "target_review_issues_open")
	consume(false)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), target.ID, issue.Issue.RecordID, workitemtx.UpdateRecordTxInput{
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
