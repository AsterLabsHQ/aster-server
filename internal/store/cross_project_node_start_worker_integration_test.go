package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestCrossProjectNodeStartWorkerRetryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.AttachCrossSpaceForTest(newDefinitionTestStore(db))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "跨项目启动重试")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "step", Key: "step", Name: "工序", IsTask: true})
	release := publishDefinitionFixture(t, repo, actor, space.ID, config)
	createProject := func(name string) store.Project {
		t.Helper()
		result, err := createProjectFromDefinition(ctx, repo, actor, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return result
	}
	source, target := createProject("上游工序"), createProject("下游节点")
	root, err := createRecordForTest(repo, ctx, actor, target.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "重试启动", RoleAssignments: map[string][]string{"lead": {actor.MemberID}},
	}, "")
	must(t, err)
	task, err := createRecordForTest(repo, ctx, actor, source.ID, store.CreateRecordInput{TypeID: "step", Title: "执行工序"}, "")
	must(t, err)
	underway, complete := "in_progress", "done"
	task, err = updateRecordForTest(repo, ctx, actor, source.ID, task.ID, store.UpdateRecordInput{Revision: task.Revision, Status: &underway})
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, actor, target.ID, root.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + root.ID + ":build", Revision: planActivityRevisionFixture(t, repo, actor, target.ID, root.ID, "node:"+root.ID+":build"), Kind: "finish_to_start",
		Predecessor: store.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: task.ID, ActivityID: "record:" + task.ID},
	})
	must(t, err)
	waiting, err := repo.ActOnRecordNode(ctx, actor, target.ID, root.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, actor, target.ID, root.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
	})
	must(t, err)
	requireNodeState(t, waiting, "build", "waiting")

	const direction, workflowID, automaticID = store.CrossSpaceSyncSourceToTarget, "delivery-flow", "accept-delivery"
	receivingSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "依赖启动联动接收")
	must(t, err)
	receivingConfig := nodeFlowConfiguration()
	receivingConfig.Workflows[0].NodeFlow = &store.ProjectNodeFlow{
		StartNodeID: automaticID, InProgressStatusID: "building", CompletedStatusID: "released",
		Nodes: []store.ProjectWorkflowNode{{ID: automaticID, Name: "自动接收交付", Completion: "automatic"}},
	}
	receivingRelease := publishDefinitionFixture(t, repo, actor, receivingSpace.ID, receivingConfig)
	receivingProject, err := createProjectFromDefinition(ctx, repo, actor, store.CreateProjectInput{
		Name: "依赖启动联动接收项目", SpaceID: receivingSpace.ID}, receivingRelease.Revision)
	must(t, err)
	receivingRecord, err := createRecordForTest(repo, ctx, actor, receivingProject.ID, store.CreateRecordInput{TypeID: "delivery", Title: "等待实施节点到达"}, "")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(actor), space.ID, store.CreateCrossSpaceRelationInput{
		Name: "实施启动联动", ReverseName: "实施来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: target.ID, TypeID: "delivery", WorkflowIDs: []string{workflowID}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: receivingSpace.ID, ProjectID: receivingProject.ID, TypeID: "delivery", WorkflowIDs: []string{workflowID}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(actor), receivingSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(actor), space.ID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{workflowID}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(actor), receivingSpace.ID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []store.CrossSpaceFlowRule{{Name: "实施到达后自动接收", Mode: store.CrossSpaceFlowPrerequisite,
			Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowNodeActivated, WorkflowID: workflowID, NodeID: "build"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: workflowID, NodeID: automaticID}}},
	})
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(actor), target.ID, root.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: receivingProject.ID, TargetRecordID: receivingRecord.ID,
	})
	must(t, err)
	worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("expected the link addition to check the still-waiting prerequisite")
	}
	assertReceiver := func(expected string) {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, actor, receivingProject.ID, receivingRecord.ID)
		must(t, err)
		requireNodeState(t, flow, automaticID, expected)
	}
	assertReceiver("active")

	_, err = updateRecordForTest(repo, ctx, actor, source.ID, task.ID, store.UpdateRecordInput{Revision: task.Revision, Status: &complete})
	must(t, err)
	var jobID int64
	var originalReady time.Time
	must(t, db.QueryRowContext(ctx, `SELECT id,ready_at FROM cross_project_node_start_jobs
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, actor.TenantID, target.ID, root.ID).Scan(&jobID, &originalReady))

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_cross_project_start_event
		CHECK (payload #>> '{actor,kind}' IS DISTINCT FROM 'system')`)
	must(t, err)
	worked, err = store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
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
	unchanged, err := repo.RecordNodeFlow(ctx, actor, target.ID, root.ID)
	must(t, err)
	requireNodeState(t, unchanged, "build", "waiting")
	if unchanged.Revision != waiting.Revision {
		t.Fatalf("failed activation changed downstream revision from %d to %d", waiting.Revision, unchanged.Revision)
	}
	worked, err = store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("rolled-back dependency activation queued a cross-space recheck")
	}
	assertReceiver("active")

	// An obsolete job with an earlier due time must still drain and cannot activate a node.
	var obsoleteID int64
	must(t, db.QueryRowContext(ctx, `INSERT INTO cross_project_node_start_jobs (tenant_id,project_id,record_id,ready_at)
		VALUES ($1,$2,$3,$4::timestamptz - interval '1 second') RETURNING id`, actor.TenantID, source.ID, task.ID, originalReady).Scan(&obsoleteID))
	worked, err = store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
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
	worked, err = store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if !worked {
		t.Fatal("the failed job did not retry")
	}
	active, err := repo.RecordNodeFlow(ctx, actor, target.ID, root.ID)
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
	worked, err = store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("dependency worker's node activation did not queue a cross-space recheck")
	}
	assertReceiver("completed")
	worked, err = store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("applied cross-space recheck left duplicate jobs")
	}
	worked, err = store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if worked {
		t.Fatal("queue should be empty after the successful retry")
	}
}
