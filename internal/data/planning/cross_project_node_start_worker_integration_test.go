package planning_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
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
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		result, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		return result
	}
	source, target := createProject("上游工序"), createProject("下游节点")
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), target.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "重试启动", RoleAssignments: map[string][]string{"lead": {actor.MemberID}},
	}, "")
	must(t, err)
	task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "step", Title: "执行工序"}, "")
	must(t, err)
	underway, complete := "in_progress", "done"
	task, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), source.ID, task.ID, workitemtx.UpdateRecordTxInput{Revision: task.Revision, Status: &underway})
	must(t, err)
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(actor), target.ID, root.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + root.ID + ":build", Revision: planActivityRevisionFixture(t, repo, actor, target.ID, root.ID, "node:"+root.ID+":build"), Kind: "finish_to_start",
		Predecessor: planning.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: task.ID, ActivityID: "record:" + task.ID},
	})
	must(t, err)
	waiting, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), target.ID, root.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, actor, target.ID, root.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
	})
	must(t, err)
	requireNodeState(t, waiting, "build", "waiting")

	const direction, workflowID, automaticID = crossspacemodel.CrossSpaceSyncSourceToTarget, "delivery-flow", "accept-delivery"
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
	receivingRecord, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), receivingProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "等待实施节点到达"}, "")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(actor), space.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "实施启动联动", ReverseName: "实施来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: target.ID, TypeID: "delivery", WorkflowIDs: []string{workflowID}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: receivingSpace.ID, ProjectID: receivingProject.ID, TypeID: "delivery", WorkflowIDs: []string{workflowID}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(actor), receivingSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(actor), space.ID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{workflowID}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(actor), receivingSpace.ID, relation.ID, direction, crossspacemodel.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []crossspacemodel.CrossSpaceFlowRule{{Name: "实施到达后自动接收", Mode: crossspacemodel.CrossSpaceFlowPrerequisite,
			Source: crossspacemodel.CrossSpaceFlowSource{Kind: crossspacemodel.CrossSpaceFlowNodeActivated, WorkflowID: workflowID, NodeID: "build"},
			Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: workflowID, NodeID: automaticID}}},
	})
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), target.ID, root.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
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

	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), source.ID, task.ID, workitemtx.UpdateRecordTxInput{Revision: task.Revision, Status: &complete})
	must(t, err)
	var jobID int64
	var originalReady time.Time
	must(t, db.QueryRowContext(ctx, `SELECT id,ready_at FROM cross_project_node_start_jobs
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, actor.TenantID, target.ID, root.ID).Scan(&jobID, &originalReady))
	streamTail := func() int64 {
		t.Helper()
		var sequence int64
		must(t, db.QueryRowContext(ctx, `SELECT last_sequence FROM event_log_streams
			WHERE (tenant_id,scope_kind,scope_id)=($1,'project',$2)`, actor.TenantID, target.ID).Scan(&sequence))
		return sequence
	}
	beforeActivation := streamTail()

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
	// Fail after the activation has already written its outbox row and staged a log entry.
	_, err = db.ExecContext(ctx, `
		CREATE FUNCTION reject_node_start_after_event() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM event_outbox
				WHERE (tenant_id,project_id)=(OLD.tenant_id,OLD.project_id)
				AND event_type='work_item.node_activated' AND payload #>> '{resource,id}'=OLD.record_id::text
				AND payload #>> '{data,nodeId}'='build') THEN
				RAISE EXCEPTION 'expected an activation before deleting its job';
			END IF;
			RAISE EXCEPTION 'reject job deletion after activation';
		END;
		$$;
		CREATE TRIGGER reject_node_start_after_event BEFORE DELETE ON cross_project_node_start_jobs
		FOR EACH ROW EXECUTE FUNCTION reject_node_start_after_event()`)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE cross_project_node_start_jobs SET ready_at=now() WHERE id=$1`, jobID)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at=clock_timestamp()
		WHERE queue_kind='cross_project_node_start' AND job_key=$1::bigint::text`, jobID)
	must(t, err)
	worked, err = repo.Planning.RunNextCrossProjectNodeStart(ctx)
	if !worked || err == nil || !strings.Contains(err.Error(), "reject job deletion after activation") {
		t.Fatalf("expected an outbox write followed by a durable retry, got worked=%t, err=%v", worked, err)
	}
	must(t, db.QueryRowContext(ctx, `SELECT attempts FROM cross_project_node_start_jobs WHERE id=$1`, jobID).Scan(&attempts))
	if tail := streamTail(); attempts != 2 || tail != beforeActivation {
		t.Fatalf("rolled-back activation affected log sequence allocation or lost its retry: attempts=%d, tail=%d, want tail=%d", attempts, tail, beforeActivation)
	}
	worked, err = repo.CrossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("rolled-back staged activation queued a cross-space recheck")
	}
	_, err = db.ExecContext(ctx, `
		DROP TRIGGER reject_node_start_after_event ON cross_project_node_start_jobs;
		DROP FUNCTION reject_node_start_after_event()`)
	must(t, err)

	_, err = db.ExecContext(ctx, `UPDATE cross_project_node_start_jobs SET ready_at=now() WHERE id=$1`, jobID)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at=clock_timestamp()
		WHERE queue_kind='cross_project_node_start' AND job_key=$1::bigint::text`, jobID)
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
	var activationSequence int64
	must(t, db.QueryRowContext(ctx, `
		SELECT q.stream_sequence FROM event_outbox AS o JOIN event_log_positions AS q
			ON (q.tenant_id,q.scope_kind,q.scope_id,q.event_id)=(o.tenant_id,'project',o.project_id,o.event_id)
		WHERE (o.tenant_id,o.project_id)=($1,$2) AND o.event_type='work_item.node_activated'
			AND o.payload #>> '{resource,id}'=$3 AND o.payload #>> '{data,nodeId}'='build'
			AND o.payload #>> '{actor,kind}'='system'`, actor.TenantID, target.ID, root.ID).Scan(&activationSequence))
	if activationSequence != beforeActivation+1 {
		t.Fatalf("retried activation sequence=%d, want %d without a rollback gap", activationSequence, beforeActivation+1)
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
