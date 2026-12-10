package planning_test

import (
	"encoding/json"
	"testing"
	"time"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestCrossProjectNodeStartWorkerRetryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	crossSpace := repo.CrossSpace
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "跨项目启动重试")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "step", Key: "step", Name: "工序", IsTask: true})
	release := publishPlanTemplate(t, repo, actor, space.ID, config)
	createProject := func(name string) definitionkit.Project {
		t.Helper()
		result, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		return result
	}
	source, target := createProject("上游工序"), createProject("下游节点")
	root, err := repo.WorkItems.CreateRecord(ctx, workItemActor(actor), target.ID, workitemkit.CreateWorkItemInput{
		TypeID: "delivery", Title: "重试启动", RoleAssignments: map[string][]string{"lead": {actor.MemberID}},
	}, "")
	must(t, err)
	task, err := repo.WorkItems.CreateRecord(ctx, workItemActor(actor), source.ID, workitemkit.CreateWorkItemInput{TypeID: "step", Title: "执行工序"}, "")
	must(t, err)
	underway, complete := "in_progress", "done"
	task, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), source.ID, task.ID, workitemkit.UpdateRecordTxInput{Revision: task.Revision, Status: &underway})
	must(t, err)
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(actor), target.ID, root.ID, planning.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + root.ID + ":build", Revision: planActivityRevisionFixture(t, repo, actor, target.ID, root.ID, "node:"+root.ID+":build"), Kind: "finish_to_start",
		Predecessor: planning.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: task.ID, ActivityID: "record:" + task.ID},
	})
	must(t, err)
	waiting, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), target.ID, root.ID, "intake", workitemkit.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, actor, target.ID, root.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
	})
	must(t, err)
	requireNodeState(t, waiting, "build", "waiting")

	const direction, workflowID, automaticID = crossspacekit.CrossSpaceSyncSourceToTarget, "delivery-flow", "accept-delivery"
	receivingSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "依赖启动联动接收")
	must(t, err)
	receivingConfig := projectfixture.NodeFlowDefinition()
	receivingConfig.Workflows[0].NodeFlow = &configmodel.ProjectNodeFlow{
		StartNodeID: automaticID, InProgressStatusID: "building", CompletedStatusID: "released",
		Nodes: []configmodel.ProjectWorkflowNode{{ID: automaticID, Name: "自动接收交付", Completion: "automatic"}},
	}
	receivingRelease := publishPlanTemplate(t, repo, actor, receivingSpace.ID, receivingConfig)
	receivingProject, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{
		Name: "依赖启动联动接收项目", SpaceID: receivingSpace.ID, TemplateID: receivingRelease.ID, TemplateRevision: receivingRelease.Revision})
	must(t, err)
	receivingRecord, err := repo.WorkItems.CreateRecord(ctx, workItemActor(actor), receivingProject.ID, workitemkit.CreateWorkItemInput{TypeID: "delivery", Title: "等待实施节点到达"}, "")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(actor), space.ID, crossspacekit.CreateCrossSpaceRelationInput{
		Name: "实施启动联动", ReverseName: "实施来源",
		Source: crossspacekit.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: target.ID, TypeID: "delivery", WorkflowIDs: []string{workflowID}},
		Target: crossspacekit.CrossSpaceRelationEndpoint{SpaceID: receivingSpace.ID, ProjectID: receivingProject.ID, TypeID: "delivery", WorkflowIDs: []string{workflowID}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(actor), receivingSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(actor), space.ID, relation.ID, direction,
		crossspacekit.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{workflowID}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(actor), receivingSpace.ID, relation.ID, direction, crossspacekit.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []crossspacekit.CrossSpaceFlowRule{{Name: "实施到达后自动接收", Mode: crossspacekit.CrossSpaceFlowPrerequisite,
			Source: crossspacekit.CrossSpaceFlowSource{Kind: crossspacekit.CrossSpaceFlowNodeActivated, WorkflowID: workflowID, NodeID: "build"},
			Target: crossspacekit.CrossSpaceFlowTarget{WorkflowID: workflowID, NodeID: automaticID}}},
	})
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), target.ID, root.ID, crossspacekit.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: receivingProject.ID, TargetRecordID: receivingRecord.ID,
	})
	must(t, err)
	worked, err := repo.CrossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("expected the link addition to check the still-waiting prerequisite")
	}
	assertReceiver := func(expected string) {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(actor), receivingProject.ID, receivingRecord.ID)
		must(t, err)
		requireNodeState(t, flow, automaticID, expected)
	}
	assertReceiver("active")

	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), source.ID, task.ID, workitemkit.UpdateRecordTxInput{Revision: task.Revision, Status: &complete})
	must(t, err)
	var jobID int64
	var originalReady time.Time
	must(t, db.QueryRowContext(ctx, `SELECT id,ready_at FROM cross_project_node_start_jobs
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, actor.TenantID, target.ID, root.ID).Scan(&jobID, &originalReady))

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_cross_project_start_event
		CHECK (payload #>> '{actor,kind}' IS DISTINCT FROM 'system')`)
	must(t, err)
	worked, err = repo.Planning.RunNextCrossProjectNodeStart(ctx)
	if !worked || err == nil {
		t.Fatalf("expected the worker to retain and defer the failed job, got worked=%t, err=%v", worked, err)
	}
	var attempts int
	var retryReady time.Time
	must(t, db.QueryRowContext(ctx, `SELECT attempts,ready_at FROM cross_project_node_start_jobs WHERE id=$1`, jobID).
		Scan(&attempts, &retryReady))
	if attempts != 1 || !retryReady.After(originalReady) {
		t.Fatalf("job did not advance its retry schedule: attempts=%d, original=%s, retry=%s", attempts, originalReady, retryReady)
	}
	unchanged, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(actor), target.ID, root.ID)
	must(t, err)
	requireNodeState(t, unchanged, "build", "waiting")
	if unchanged.Revision != waiting.Revision {
		t.Fatalf("failed activation changed downstream revision from %d to %d", waiting.Revision, unchanged.Revision)
	}
	worked, err = repo.CrossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("rolled-back dependency activation queued a cross-space recheck")
	}
	assertReceiver("active")

	// An obsolete job with an earlier due time must still drain and cannot activate a node.
	var obsoleteID int64
	must(t, db.QueryRowContext(ctx, `INSERT INTO cross_project_node_start_jobs (tenant_id,project_id,record_id,ready_at)
		VALUES ($1,$2,$3,$4::timestamptz - interval '1 second') RETURNING id`, actor.TenantID, source.ID, task.ID, originalReady).Scan(&obsoleteID))
	worked, err = repo.Planning.RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if !worked {
		t.Fatal("the ready obsolete job was not drained")
	}
	var obsoleteExists bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM cross_project_node_start_jobs WHERE id=$1)`, obsoleteID).Scan(&obsoleteExists))
	if obsoleteExists {
		t.Fatal("the obsolete job remained in the queue")
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_cross_project_start_event`)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE cross_project_node_start_jobs SET ready_at=now() WHERE id=$1`, jobID)
	must(t, err)
	worked, err = repo.Planning.RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if !worked {
		t.Fatal("the failed job did not retry")
	}
	active, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(actor), target.ID, root.ID)
	must(t, err)
	round := requireNodeState(t, active, "build", "active")
	if round.Attempt != 1 || active.Revision != waiting.Revision+1 {
		t.Fatalf("retry itself did not open exactly one round and revision: attempt=%d revision=%d", round.Attempt, active.Revision)
	}
	var events, customerEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*),
		count(*) FILTER (WHERE customer_visible AND NOT (customer_payload ? 'actor'))
		FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.node_activated'
		  AND payload #>> '{resource,id}'=$3 AND payload #>> '{data,nodeId}'='build'
		  AND payload #>> '{actor,kind}'='system'`, actor.TenantID, target.ID, root.ID).Scan(&events, &customerEvents))
	if events != 1 || customerEvents != 1 {
		t.Fatalf("expected one activation with internal system actor and redacted public actor, got %d internal, %d public", events, customerEvents)
	}
	worked, err = repo.CrossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("dependency worker's node activation did not queue a cross-space recheck")
	}
	assertReceiver("completed")
	worked, err = repo.CrossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("applied cross-space recheck left duplicate jobs")
	}
	worked, err = repo.Planning.RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if worked {
		t.Fatal("queue should be empty after the successful retry")
	}
}
