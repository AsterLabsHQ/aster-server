package store_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestCrossProjectNodeStartsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	upstreamEditor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨项目节点启动")
	must(t, err)
	const flowID = "handoff"
	config := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "handoff-record", Key: "handoff-record", Name: "交接单", RoleIDs: []string{"lead"},
				WorkflowIDs: []string{flowID}, DefaultWorkflowID: flowID},
			{ID: "handoff-task", Key: "handoff-task", Name: "交接任务", IsTask: true},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Workflows: []store.ProjectWorkflow{{
			ID: flowID, Key: flowID, Name: "交接流程", InitialStatusID: "todo",
			Statuses: []store.WorkflowStatus{
				{ID: "todo", Name: "待办", Category: "todo"},
				{ID: "in_progress", Name: "进行中", Category: "in_progress"},
				{ID: "done", Name: "完成", Category: "done"},
			},
			NodeFlow: &store.ProjectNodeFlow{
				StartNodeID: "prepare", InProgressStatusID: "in_progress", CompletedStatusID: "done",
				Nodes: []store.ProjectWorkflowNode{
					{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"lead"}},
					{ID: "deliver", Name: "交付", Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"prepare"}},
				},
				Edges: []store.ProjectNodeEdge{{From: "prepare", To: "deliver"}},
			},
		}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project
	}
	upstream, downstream := createProject("上游实施"), createProject("下游验收")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), upstream.ID, upstreamEditor.MemberID, "editor")
	must(t, err)
	create := func(project store.Project, input store.CreateRecordInput) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	createRoot := func(project store.Project, lead, title string) store.Record {
		return create(project, store.CreateRecordInput{TypeID: "handoff-record", Title: title,
			RoleAssignments: map[string][]string{"lead": {lead}}})
	}
	sourceRoot := createRoot(upstream, upstreamEditor.MemberID, "上游节点")
	targetRoot := createRoot(downstream, admin.MemberID, "下游节点")
	task := create(upstream, store.CreateRecordInput{TypeID: "handoff-task", Title: "上游任务"})
	inProgress, done := "in_progress", "done"
	changeStatus := func(actor store.Principal, record store.Record, status *string) (store.Record, error) {
		return updateRecordForTest(repo, ctx, actor, upstream.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: status})
	}
	task, err = changeStatus(upstreamEditor, task, &inProgress)
	must(t, err)
	readFlow := func(actor store.Principal, project store.Project, root store.Record) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, actor, project.ID, root.ID)
		must(t, err)
		return flow
	}
	act := func(actor store.Principal, project store.Project, root store.Record, node string, action store.RecordNodeActionInput) (store.RecordNodeFlow, error) {
		return repo.ActOnRecordNode(ctx, actor, project.ID, root.ID, node, action)
	}
	confirm := func(actor store.Principal, project store.Project, root store.Record, flow store.RecordNodeFlow, node string) store.RecordNodeFlow {
		t.Helper()
		active := requireNodeState(t, flow, node, "active")
		next, err := act(actor, project, root, node, store.RecordNodeActionInput{
			Revision: active.ActionRevision, Attempt: active.Attempt, Action: "confirm",
		})
		must(t, err)
		return next
	}
	peer := func(root store.Record, activity string) store.CrossProjectPlanEndpoint {
		return store.CrossProjectPlanEndpoint{ProjectID: upstream.ID, RootRecordID: root.ID, ActivityID: activity}
	}
	nodeID := func(record store.Record, node string) string { return "node:" + record.ID + ":" + node }
	set := func(root store.Record, activity string, revision int64, predecessor store.CrossProjectPlanEndpoint, kind string, remove bool) (store.RecordPlanActivityDependencyResult, error) {
		return store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, downstream.ID, root.ID, store.UpdateCrossProjectPlanDependencyInput{
			TargetID: nodeID(root, activity), Revision: planActivityRevisionFixture(t, repo, admin, downstream.ID, root.ID, nodeID(root, activity)), Predecessor: predecessor, Kind: kind, Remove: remove,
		})
	}
	taskEndpoint := peer(task, "record:"+task.ID)
	nodeEndpoint := peer(sourceRoot, nodeID(sourceRoot, "prepare"))
	const fs, ff = "finish_to_start", "finish_to_finish"
	_, err = set(targetRoot, "prepare", targetRoot.Revision, taskEndpoint, fs, false)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_predecessor_incomplete")
	first, err := set(targetRoot, "deliver", targetRoot.Revision, taskEndpoint, fs, false)
	must(t, err)
	_, err = set(targetRoot, "deliver", first.Revision, nodeEndpoint, fs, false)
	must(t, err)
	waiting := confirm(admin, downstream, targetRoot, readFlow(admin, downstream, targetRoot), "prepare")
	requireNodeState(t, waiting, "deliver", "waiting")
	_, err = repo.RecordNodeFlow(ctx, upstreamEditor, downstream.ID, targetRoot.ID)
	requireStatus(t, err, http.StatusNotFound)

	drain := func() int {
		t.Helper()
		for processed := 0; processed < 10; processed++ {
			worked, err := store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
			must(t, err)
			if !worked {
				return processed
			}
		}
		t.Fatal("node activation queue did not drain")
		return 0
	}
	assertWaiting := func() {
		t.Helper()
		flow := readFlow(admin, downstream, targetRoot)
		requireNodeState(t, flow, "deliver", "waiting")
		if flow.Revision != waiting.Revision {
			t.Fatalf("an unsatisfied wakeup changed target revision from %d to %d", waiting.Revision, flow.Revision)
		}
	}

	readStatusClock := func() (string, int64, time.Time) {
		t.Helper()
		var status string
		var revision int64
		var enteredAt time.Time
		must(t, db.QueryRowContext(ctx, `SELECT status,status_entered_revision,status_entered_at FROM records
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, upstream.ID, task.ID).Scan(&status, &revision, &enteredAt))
		return status, revision, enteredAt
	}
	statusBefore, revisionBefore, enteredAtBefore := readStatusClock()
	if statusBefore != inProgress || revisionBefore != task.Revision {
		t.Fatalf("status transition did not stamp its revision: %q at %d", statusBefore, revisionBefore)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_node_start_source_event
		CHECK (event_type <> 'work_item.status_changed' OR request_id <> 'reject-node-start-source')`)
	must(t, err)
	rejectedActor := upstreamEditor
	rejectedActor.RequestID = "reject-node-start-source"
	if _, err := changeStatus(rejectedActor, task, &done); err == nil {
		t.Fatal("expected simulated source rollback")
	}
	if status, revision, enteredAt := readStatusClock(); status != statusBefore || revision != revisionBefore || !enteredAt.Equal(enteredAtBefore) {
		t.Fatalf("rolled-back status transition left %q at revision %d entered %v", status, revision, enteredAt)
	}
	if jobs := drain(); jobs != 0 {
		t.Fatalf("source rollback left %d jobs", jobs)
	}
	assertWaiting()
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_node_start_source_event`)
	must(t, err)
	busyTarget, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer busyTarget.Rollback()
	_, err = busyTarget.ExecContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, admin.TenantID, downstream.ID)
	must(t, err)
	sourceContext, stopSource := context.WithTimeout(ctx, 3*time.Second)
	_, err = updateRecordForTest(repo, sourceContext, upstreamEditor, upstream.ID, task.ID,
		store.UpdateRecordInput{Revision: task.Revision, Status: &done})
	stopSource()
	must(t, err)
	worked, err := store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if worked {
		t.Fatal("worker should leave a job whose target project is locked")
	}
	err = busyTarget.Commit()
	must(t, err)
	if drain() == 0 {
		t.Fatal("task completion did not enqueue a wakeup")
	}
	assertWaiting()

	readDwellClock := func() sql.NullTime {
		t.Helper()
		var openedAt sql.NullTime
		must(t, db.QueryRowContext(ctx, `SELECT dwell_opened_at FROM record_node_attempts
			WHERE (tenant_id,project_id,record_id,node_id,attempt)=($1,$2,$3,'prepare',1)`,
			admin.TenantID, upstream.ID, sourceRoot.ID).Scan(&openedAt))
		return openedAt
	}
	dwellBefore := readDwellClock()
	if !dwellBefore.Valid {
		t.Fatal("an active node has no dwell clock")
	}
	flowBefore := readFlow(upstreamEditor, upstream, sourceRoot)
	activePreparation := requireNodeState(t, flowBefore, "prepare", "active")
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_node_start_completion
		CHECK (event_type <> 'work_item.node_completed') NOT VALID`)
	must(t, err)
	if _, err := act(upstreamEditor, upstream, sourceRoot, "prepare", store.RecordNodeActionInput{
		Revision: activePreparation.ActionRevision, Attempt: activePreparation.Attempt, Action: "confirm",
	}); err == nil {
		t.Fatal("node completion succeeded after its audit event was rejected")
	}
	if after := readDwellClock(); !after.Valid || !after.Time.Equal(dwellBefore.Time) {
		t.Fatalf("rolled-back completion changed its dwell clock: before %v, after %v", dwellBefore, after)
	}
	if jobs := drain(); jobs != 0 {
		t.Fatalf("rolled-back node completion left %d jobs", jobs)
	}
	requireNodeState(t, readFlow(upstreamEditor, upstream, sourceRoot), "prepare", "active")
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_node_start_completion`)
	must(t, err)
	source := confirm(upstreamEditor, upstream, sourceRoot, flowBefore, "prepare")
	if after := readDwellClock(); after.Valid {
		t.Fatalf("completed node retained its dwell clock: %v", after.Time)
	}
	delivery := requireNodeState(t, source, "deliver", "active")
	returned, err := act(upstreamEditor, upstream, sourceRoot, "deliver", store.RecordNodeActionInput{
		Revision: delivery.ActionRevision, Attempt: delivery.Attempt, Action: "return", TargetNodeID: "prepare", Reason: "重新准备",
	})
	must(t, err)
	if drain() == 0 {
		t.Fatal("node completion did not enqueue a wakeup")
	}
	assertWaiting()
	confirm(upstreamEditor, upstream, sourceRoot, returned, "prepare")
	_, err = db.ExecContext(ctx, `INSERT INTO cross_project_node_start_jobs (tenant_id,project_id,record_id)
		SELECT tenant_id,project_id,record_id FROM cross_project_node_start_jobs
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, admin.TenantID, downstream.ID, targetRoot.ID)
	must(t, err)
	if drain() != 2 {
		t.Fatal("expected the original and duplicate wakeups to be consumed")
	}
	active := readFlow(admin, downstream, targetRoot)
	if round := requireNodeState(t, active, "deliver", "active"); round.Attempt != 1 || active.Revision != waiting.Revision+1 {
		t.Fatalf("expected exactly one activation and revision, got %+v", active)
	}
	if drain() != 0 {
		t.Fatal("reconciliation left more jobs")
	}
	var published int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.node_activated'
		  AND payload #>> '{resource,id}'=$3 AND payload #>> '{data,nodeId}'='deliver'
		  AND payload->'actor' = '{"kind":"system"}'::jsonb
		  AND NOT (payload->'data' ?| array['predecessorId','predecessorProjectId','predecessorRecordId'])`,
		admin.TenantID, downstream.ID, targetRoot.ID).Scan(&published))
	if published != 1 {
		t.Fatalf("expected one target-scoped system event, got %d", published)
	}
	history, err := readWorkItemRecordHistory(repo, ctx, admin, downstream.ID, targetRoot.ID, store.RecordPageQuery{})
	must(t, err)
	foundSystem := false
	for _, entry := range history.Items {
		foundSystem = foundSystem || entry.Type == "work_item.node_activated" && entry.Actor.Kind == "system" && entry.Actor.Name == "系统"
	}
	if !foundSystem {
		t.Fatal("history did not report system activation")
	}

	another := createRoot(downstream, admin.MemberID, "撤销启动约束")
	incompleteNode := peer(sourceRoot, nodeID(sourceRoot, "deliver"))
	_, err = set(another, "deliver", another.Revision, incompleteNode, fs, false)
	must(t, err)
	waiting = confirm(admin, downstream, another, readFlow(admin, downstream, another), "prepare")
	requireNodeState(t, waiting, "deliver", "waiting")
	retyped, err := set(another, "deliver", waiting.Revision, incompleteNode, ff, false)
	must(t, err)
	released := readFlow(admin, downstream, another)
	node := requireNodeState(t, released, "deliver", "active")
	if released.Revision != retyped.Revision || released.Revision != waiting.Revision+1 {
		t.Fatalf("retyping should open the eligible node in one revision: %+v", released)
	}
	_, err = act(admin, downstream, another, "deliver", store.RecordNodeActionInput{
		Revision: node.ActionRevision, Attempt: node.Attempt, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	_, err = set(another, "deliver", released.Revision, incompleteNode, "", true)
	must(t, err)
	confirm(admin, downstream, another, readFlow(admin, downstream, another), "deliver")
}
