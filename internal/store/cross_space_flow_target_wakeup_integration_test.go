package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/reviewfixture"
)

func TestCrossSpaceFlowTargetWakeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	const direction = store.CrossSpaceSyncSourceToTarget
	const flowID, gateID = "target-flow", "automatic-gate"
	project := func(name string, config store.ProjectDefinition, spaceID string, revision int64) (store.Project, int64) {
		t.Helper()
		if spaceID == "" {
			space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name+"空间")
			must(t, err)
			spaceID = space.ID
			config.Revision = 1
			release := publishDefinitionFixture(t, repo, owner, spaceID, config)
			revision = release.Revision
		}
		item, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: spaceID}, revision)
		must(t, err)
		return item, revision
	}
	sourceConfig := sampleProjectDefinition()
	source1, release := project("来源甲", sourceConfig, "", 0)
	source2, _ := project("来源乙", sourceConfig, source1.SpaceID, release)
	targetConfig := sampleProjectDefinition()
	targetConfig.Relations = append(targetConfig.Relations, store.Relation{ID: "review-issues", Name: "Review issues", ReverseName: "Reviewed work",
		SourceTypeID: "bug", TargetTypeID: "requirement"})
	targetConfig.Types[0].WorkflowIDs = append(targetConfig.Types[0].WorkflowIDs, flowID)
	targetConfig.Workflows = append(targetConfig.Workflows, store.ProjectWorkflow{ID: flowID, Key: flowID, Name: "接收流程", InitialStatusID: "draft",
		Statuses: []store.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "active", Name: "处理中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"}},
		NodeFlow: &store.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []store.ProjectWorkflowNode{{ID: "prepare", Name: "准备", RoleIDs: []string{"qa"}},
				{ID: gateID, Name: "自动门禁", Completion: "automatic",
					Issues: &store.ProjectNodeReviewIssues{TypeID: "requirement", RelationID: "review-issues", BlockCompletion: store.ReviewIssuesBlockOpen}},
				{ID: "review", Name: "人工复核", RoleIDs: []string{"qa"}, ReturnToNodeIDs: []string{gateID}}},
			Edges: []store.ProjectNodeEdge{{From: "prepare", To: gateID}, {From: gateID, To: "review"}},
		}})
	target, _ := project("接收项目", targetConfig, "", 0)
	// A relation connects two projects, so each source project has its own gate relation.
	type gateRelation struct {
		relation store.CrossSpaceRelation
		grant    store.CrossSpaceFlowDirection
	}
	connect := func(source store.Project, name string) gateRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: name + "来源",
			Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
			Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{flowID}},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction,
			store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
		must(t, err)
		_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
			Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
			Rules: []store.CrossSpaceFlowRule{{Name: "全部来源完成", Mode: store.CrossSpaceFlowPrerequisite,
				Source: store.CrossSpaceFlowSource{WorkflowID: "regular", Kind: store.CrossSpaceFlowStatusTransition, FromStatusID: "open", ToStatusID: "closed"},
				Target: store.CrossSpaceFlowTarget{WorkflowID: flowID, NodeID: gateID}}},
		})
		must(t, err)
		return gateRelation{relation: relation, grant: grant}
	}
	gates := map[string]gateRelation{source1.ID: connect(source1, "跨项目门禁甲"), source2.ID: connect(source2, "跨项目门禁乙")}
	relation, grant := gates[source1.ID].relation, gates[source1.ID].grant
	create := func(projectID, workflow, title string) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: "bug", Title: title, WorkflowID: workflow}
		if workflow == flowID {
			input.RoleAssignments = map[string][]string{"qa": {owner.MemberID}}
		}
		item, err := createRecordForTest(repo, ctx, owner, projectID, input, "")
		must(t, err)
		return item
	}
	link := func(projectID, sourceID, targetID string) store.CrossSpaceRecordLink {
		t.Helper()
		item, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), projectID, sourceID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: gates[projectID].relation.ID, TargetProjectID: target.ID, TargetRecordID: targetID,
		})
		must(t, err)
		return item
	}
	finish := func(projectID string, source store.Record) {
		t.Helper()
		status := "closed"
		_, err := updateRecordForTest(repo, ctx, owner, projectID, source.ID, store.UpdateRecordInput{Revision: source.Revision, Status: &status})
		must(t, err)
	}
	flow := func(recordID string) store.RecordNodeFlow {
		t.Helper()
		current, err := repo.RecordNodeFlow(ctx, owner, target.ID, recordID)
		must(t, err)
		return current
	}
	act := func(recordID, nodeID, action, returnTo string) {
		t.Helper()
		current := flow(recordID)
		node := requireNodeState(t, current, nodeID, "active")
		input := store.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt, Action: action, TargetNodeID: returnTo}
		if returnTo != "" {
			input.Reason = "复核后重新启动"
		}
		_, err := repo.ActOnRecordNode(ctx, owner, target.ID, recordID, nodeID, input)
		must(t, err)
	}
	drain := func(expected int) {
		t.Helper()
		for i := 0; i <= expected; i++ {
			worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
			must(t, err)
			if worked != (i < expected) {
				t.Fatalf("worker job %d processed=%v; expected %d jobs", i, worked, expected)
			}
		}
	}
	count := func(recordID string, attempt int, event, status, code string) int {
		t.Helper()
		var n int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_sync_jobs job
			JOIN audit_events e ON (e.tenant_id,e.project_id,e.id)=(job.tenant_id,job.target_project_id,job.target_event_id)
			WHERE (job.tenant_id,job.target_project_id,job.target_record_id,job.target_node_attempt) = ($1,$2,$3,$4)
			AND job.source_event_id IS NULL AND (e.event_type,job.status,job.code)=($5,$6,$7)`,
			owner.TenantID, target.ID, recordID, attempt, event, status, code).Scan(&n))
		return n
	}
	first := create(source1.ID, "regular", "已完成来源甲")
	second := create(source2.ID, "regular", "已完成来源乙")
	receiver := create(target.ID, flowID, "晚到达")
	link(source1.ID, first.ID, receiver.ID)
	link(source2.ID, second.ID, receiver.ID)
	finish(source1.ID, first)
	finish(source2.ID, second)
	drain(0)
	act(receiver.ID, "prepare", "confirm", "")
	if n := count(receiver.ID, 1, "work_item.node_activated", "pending", ""); n != 2 {
		t.Fatalf("target arrival queued %d jobs for two distinct source projects", n)
	}
	publishCrossSpaceTestModule(t, repo, owner, source1, "bug")
	publishCrossSpaceTestModule(t, repo, owner, target, "bug")
	originTx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer originTx.Rollback()
	_, err = originTx.ExecContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, owner.TenantID, source2.ID)
	must(t, err)
	worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("target arrival lost its wakeup")
	}
	worked, err = store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("receiver wakeup consumed a candidate while its source project was locked")
	}
	must(t, originTx.Rollback())
	requireNodeState(t, flow(receiver.ID), gateID, "completed")
	act(receiver.ID, "review", "return", gateID)
	requireNodeState(t, flow(receiver.ID), gateID, "active")
	drain(3)
	requireNodeState(t, flow(receiver.ID), gateID, "completed")
	if count(receiver.ID, 1, "work_item.node_activated", "skipped", "target_node_attempt_changed") != 1 ||
		count(receiver.ID, 2, "work_item.node_activated", "succeeded", "applied") != 1 {
		t.Fatal("reopened attempt did not receive a new wakeup or stale attempt was applied")
	}

	receiver = create(target.ID, flowID, "移除阻塞项")
	blocker := create(source2.ID, "regular", "尚未完成来源")
	blockedEdge := link(source2.ID, blocker.ID, receiver.ID)
	link(source1.ID, first.ID, receiver.ID)
	act(receiver.ID, "prepare", "confirm", "")
	drain(2)
	requireNodeState(t, flow(receiver.ID), gateID, "active")
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), source2.ID, blocker.ID, blockedEdge.ID))
	drain(1)
	requireNodeState(t, flow(receiver.ID), gateID, "completed")
	if count(receiver.ID, 1, "work_item.cross_space_unlinked", "succeeded", "applied") != 1 {
		t.Fatal("unlink did not recheck remaining prerequisites")
	}

	receiver = create(target.ID, flowID, "迁移重开轮次")
	link(source1.ID, first.ID, receiver.ID)
	act(receiver.ID, "prepare", "confirm", "")
	before, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), target.ID)
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, owner, target.SpaceID)
	must(t, err)
	for i := range draft.Workflows {
		if draft.Workflows[i].ID == flowID {
			draft.Workflows[i].Name = "新版接收流程"
			reviseWorkflow(&draft.Workflows[i])
		}
	}
	v2 := publishDefinitionFixture(t, repo, owner, target.SpaceID, draft)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, owner, target.ID, before.Revision, v2.Revision)
	must(t, err)
	input := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: adopted.Revision,
		Records: []store.RecordWorkflowMigrationRecordInput{{RecordID: receiver.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, target.ID, receiver.ID)}}}
	preview, err := previewWorkItemWorkflowMigration(repo, ctx, owner, target.ID, input)
	must(t, err)
	_, err = applyWorkItemWorkflowMigration(repo, ctx, owner, target.ID, input, preview.PreviewHash)
	must(t, err)
	migratedAttempt := requireNodeState(t, flow(receiver.ID), gateID, "active").Attempt
	drain(2)
	requireNodeState(t, flow(receiver.ID), gateID, "completed")
	if count(receiver.ID, 1, "work_item.node_activated", "skipped", "definition_changed") != 1 ||
		count(receiver.ID, migratedAttempt, "work_item.workflow_migrated", "succeeded", "applied") != 1 {
		t.Fatal("migration did not obsolete the old wake and check the migrated attempt")
	}

	receiver = create(target.ID, flowID, "评审问题门禁")
	link(source1.ID, first.ID, receiver.ID)
	act(receiver.ID, "prepare", "confirm", "")
	active := flow(receiver.ID)
	issue, err := store.ReviewForTest(repo).RaiseRecordReviewIssue(ctx, owner, target.ID, receiver.ID, gateID, reviewfixture.RaiseRecordReviewIssueInput{
		Revision: requireNodeState(t, active, gateID, "active").RaiseReviewIssueRevision, Attempt: 1, Title: "处理后再完成",
	})
	must(t, err)
	drain(1)
	requireNodeState(t, flow(receiver.ID), gateID, "active")
	if count(receiver.ID, 1, "work_item.node_activated", "skipped", "target_review_issues_open") != 1 {
		t.Fatal("an unresolved review issue did not block the prerequisite wake")
	}
	_, err = setWorkItemArchived(repo, ctx, owner, target.ID, issue.Issue.RecordID, lifecycleFixtureRevision(t, repo, owner, target.ID, issue.Issue.RecordID), true)
	must(t, err)
	drain(1)
	requireNodeState(t, flow(receiver.ID), gateID, "completed")
	if count(receiver.ID, 1, "work_item.archived", "succeeded", "applied") != 1 {
		t.Fatal("closing the issue did not wake the original prerequisite node")
	}

	receiver = create(target.ID, flowID, "授权已撤销")
	link(source1.ID, first.ID, receiver.ID)
	act(receiver.ID, "prepare", "confirm", "")
	_, err = crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source1.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{ExpectedRevision: grant.Grant.Revision})
	must(t, err)
	drain(1)
	requireNodeState(t, flow(receiver.ID), gateID, "active")
	if count(receiver.ID, 1, "work_item.node_activated", "skipped", "authorization_changed") != 1 {
		t.Fatal("revoked target wake applied or did not emit a generic skip reason")
	}
}
