package crossspace_test

import (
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

func TestCrossSpaceFlowTargetWakeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	nodes := world.Nodes
	reviews := world.Reviews
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const direction = crossspacemodel.CrossSpaceSyncSourceToTarget
	const flowID, gateID = "target-flow", "automatic-gate"
	project := func(name string, config configmodel.ProjectDefinition, spaceID string, template configmodel.Template) (definitionmodel.Project, configmodel.Template) {
		t.Helper()
		if spaceID == "" {
			space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name+"空间")
			must(t, err)
			spaceID = space.ID
			template, err = projectfixture.PublishTemplate(ctx, world.Definition, definitionActor(owner), spaceID, config)
			must(t, err)
		}
		item, err := world.Definition.CreateProject(ctx, definitionActor(owner), configmodel.CreateProjectInput{
			Name: name, SpaceID: spaceID, TemplateID: template.ID, TemplateRevision: template.Revision,
		})
		must(t, err)
		return item, template
	}
	sourceConfig := projectfixture.SampleDefinition()
	source1, release := project("来源甲", sourceConfig, "", configmodel.Template{})
	source2, _ := project("来源乙", sourceConfig, source1.SpaceID, release)
	targetConfig := projectfixture.SampleDefinition()
	targetConfig.Relations = append(targetConfig.Relations, configmodel.Relation{ID: "review-issues", Name: "Review issues", ReverseName: "Reviewed work",
		SourceTypeID: "bug", TargetTypeID: "requirement"})
	targetConfig.Types[0].WorkflowIDs = append(targetConfig.Types[0].WorkflowIDs, flowID)
	targetConfig.Workflows = append(targetConfig.Workflows, configmodel.ProjectWorkflow{ID: flowID, Key: flowID, Name: "接收流程", InitialStatusID: "draft",
		Statuses: []configmodel.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "active", Name: "处理中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"}},
		NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: "prepare", Name: "准备", RoleIDs: []string{"qa"}},
				{ID: gateID, Name: "自动门禁", Completion: "automatic",
					Issues: &configmodel.ProjectNodeReviewIssues{TypeID: "requirement", RelationID: "review-issues", BlockCompletion: configengine.ReviewIssuesBlockOpen}},
				{ID: "review", Name: "人工复核", RoleIDs: []string{"qa"}, ReturnToNodeIDs: []string{gateID}}},
			Edges: []configmodel.ProjectNodeEdge{{From: "prepare", To: gateID}, {From: gateID, To: "review"}},
		}})
	target, _ := project("接收项目", targetConfig, "", configmodel.Template{})
	// A relation connects two projects, so each source project has its own gate relation.
	type gateRelation struct {
		relation crossspacemodel.CrossSpaceRelation
		grant    crossspacemodel.CrossSpaceFlowDirection
	}
	connect := func(source definitionmodel.Project, name string) gateRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: name + "来源",
			Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
			Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{flowID}},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction,
			crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
		must(t, err)
		_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceFlowRulesInput{
			Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
			Rules: []crossspacemodel.CrossSpaceFlowRule{{Name: "全部来源完成", Mode: crossspacemodel.CrossSpaceFlowPrerequisite,
				Source: crossspacemodel.CrossSpaceFlowSource{WorkflowID: "regular", Kind: crossspacemodel.CrossSpaceFlowStatusTransition, FromStatusID: "open", ToStatusID: "closed"},
				Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: flowID, NodeID: gateID}}},
		})
		must(t, err)
		return gateRelation{relation: relation, grant: grant}
	}
	gates := map[string]gateRelation{source1.ID: connect(source1, "跨项目门禁甲"), source2.ID: connect(source2, "跨项目门禁乙")}
	relation, grant := gates[source1.ID].relation, gates[source1.ID].grant
	create := func(projectID, workflow, title string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title, WorkflowID: workflow}
		if workflow == flowID {
			input.RoleAssignments = map[string][]string{"qa": {owner.MemberID}}
		}
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), projectID, input, "")
		must(t, err)
		return item
	}
	link := func(projectID, sourceID, targetID string) crossspacemodel.CrossSpaceRecordLink {
		t.Helper()
		item, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), projectID, sourceID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: gates[projectID].relation.ID, TargetProjectID: target.ID, TargetRecordID: targetID,
		})
		must(t, err)
		return item
	}
	finish := func(projectID string, source workitemmodel.Record) {
		t.Helper()
		status := "closed"
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), projectID, source.ID, workitemtx.UpdateRecordTxInput{Revision: source.Revision, Status: &status})
		must(t, err)
	}
	flow := func(recordID string) workitemmodel.RecordNodeFlow {
		t.Helper()
		current, err := nodes.RecordNodeFlow(ctx, workItemActor(owner), target.ID, recordID)
		must(t, err)
		return current
	}
	act := func(recordID, nodeID, action, returnTo string) {
		t.Helper()
		current := flow(recordID)
		node := requireNodeState(t, current, nodeID, "active")
		input := workitemmodel.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt, Action: action, TargetNodeID: returnTo}
		if returnTo != "" {
			input.Reason = "复核后重新启动"
		}
		_, err := nodes.ActOnRecordNode(ctx, workItemActor(owner), target.ID, recordID, nodeID, input)
		must(t, err)
	}
	drain := func(expected int) {
		t.Helper()
		for i := 0; i <= expected; i++ {
			worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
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
	publishCrossSpaceTestModule(t, world, owner, source1, "bug")
	publishCrossSpaceTestModule(t, world, owner, target, "bug")
	originTx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer originTx.Rollback()
	_, err = originTx.ExecContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, owner.TenantID, source2.ID)
	must(t, err)
	worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("target arrival lost its wakeup")
	}
	worked, err = crossSpace.RunNextCrossSpaceSync(ctx)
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
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source2.ID, blocker.ID, blockedEdge.ID))
	drain(1)
	requireNodeState(t, flow(receiver.ID), gateID, "completed")
	if count(receiver.ID, 1, "work_item.cross_space_unlinked", "succeeded", "applied") != 1 {
		t.Fatal("unlink did not recheck remaining prerequisites")
	}

	receiver = create(target.ID, flowID, "迁移重开轮次")
	link(source1.ID, first.ID, receiver.ID)
	act(receiver.ID, "prepare", "confirm", "")
	draft := readProjectDefinition(t, world, owner, target.ID)
	for i := range draft.Workflows {
		if draft.Workflows[i].ID == flowID {
			draft.Workflows[i].Name = "新版接收流程"
			draft.Workflows[i].Statuses[0].Name += "（新版）"
		}
	}
	adopted, err := publishProjectDefinition(ctx, world.Definition, owner, target.ID, draft)
	must(t, err)
	input := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: adopted.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: receiver.ID, ExpectedRevision: currentWorkItemRevision(t, world, owner, target.ID, receiver.ID)}}}
	preview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(owner), target.ID, input)
	must(t, err)
	_, err = world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(owner), target.ID, input, preview.PreviewHash)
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
	issue, err := reviews.RaiseRecordReviewIssue(ctx, reviewmodel.Actor{Subject: actorSubject(owner)}, target.ID, receiver.ID, gateID, reviewmodel.RaiseRecordReviewIssueInput{
		Revision: requireNodeState(t, active, gateID, "active").RaiseReviewIssueRevision, Attempt: 1, Title: "处理后再完成",
	})
	must(t, err)
	drain(1)
	requireNodeState(t, flow(receiver.ID), gateID, "active")
	if count(receiver.ID, 1, "work_item.node_activated", "skipped", "target_review_issues_open") != 1 {
		t.Fatal("an unresolved review issue did not block the prerequisite wake")
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActor(owner), target.ID, issue.Issue.RecordID, currentWorkItemRevision(t, world, owner, target.ID, issue.Issue.RecordID), true)
	must(t, err)
	drain(1)
	requireNodeState(t, flow(receiver.ID), gateID, "completed")
	if count(receiver.ID, 1, "work_item.archived", "succeeded", "applied") != 1 {
		t.Fatal("closing the issue did not wake the original prerequisite node")
	}

	receiver = create(target.ID, flowID, "授权已撤销")
	link(source1.ID, first.ID, receiver.ID)
	act(receiver.ID, "prepare", "confirm", "")
	_, err = crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), source1.SpaceID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowGrantInput{ExpectedRevision: grant.Grant.Revision})
	must(t, err)
	drain(1)
	requireNodeState(t, flow(receiver.ID), gateID, "active")
	if count(receiver.ID, 1, "work_item.node_activated", "skipped", "authorization_changed") != 1 {
		t.Fatal("revoked target wake applied or did not emit a generic skip reason")
	}
}
