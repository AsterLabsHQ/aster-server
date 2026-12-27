package planning_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTaskDependencyRuntimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "task-dependency-runtime"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "任务依赖运行空间")
	must(t, err)
	config := batchWorkflowMigrationConfiguration()
	config.Types[0].IsTask = true
	config.Types[1].IsTask = true
	config.Workflows[0].NodeFlow.Nodes[1].FormID = "evidence-form"
	v1 := publishPlanTemplate(t, repo, actor, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{
		Name: "任务依赖运行项目", SpaceID: space.ID, TemplateID: v1.ID, TemplateRevision: v1.Revision})
	must(t, err)

	createStatusTask := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title}, "")
		must(t, err)
		return record
	}
	updateStatus := func(record workitemmodel.Record, status string) (workitemmodel.Record, error) {
		return repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
	}
	addFinishDependency := func(task, predecessor workitemmodel.Record) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO task_dependencies (tenant_id, project_id, task_id, predecessor_id, kind)
			VALUES ($1, $2, $3, $4, 'finish_to_finish')`, actor.TenantID, project.ID, task.ID, predecessor.ID)
		must(t, err)
	}

	predecessor := createStatusTask("前置任务")
	startDependent := createStatusTask("开始依赖任务")
	finishDependent := createStatusTask("完成依赖任务")
	_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies (tenant_id, project_id, task_id, predecessor_id)
		VALUES ($1, $2, $3, $4)`, actor.TenantID, project.ID, startDependent.ID, predecessor.ID)
	must(t, err)
	_, err = updateStatus(startDependent, "reviewing")
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	addFinishDependency(finishDependent, predecessor)
	finishDependent, err = updateStatus(finishDependent, "reviewing")
	must(t, err)
	_, err = updateStatus(finishDependent, "closed")
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete_for_finish")
	unchanged, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, finishDependent.ID)
	must(t, err)
	if unchanged.Revision != finishDependent.Revision || unchanged.Status != "reviewing" {
		t.Fatalf("blocked completion changed the record: %+v", unchanged)
	}

	nodeDependent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{
		Title: "节点完成依赖任务", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "qa": {actor.MemberID}},
	}, "")
	must(t, err)
	addFinishDependency(nodeDependent, predecessor)
	started, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), project.ID, nodeDependent.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, actor, project.ID, nodeDependent.ID, "intake"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	if started.Status != "building" {
		t.Fatalf("finish dependency prevented node flow progress: %+v", started)
	}
	review := requireNodeState(t, started, "review", "active")
	eventCounts := func() [2]int {
		t.Helper()
		var count [2]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND project_id=$2)`,
			actor.TenantID, project.ID).Scan(&count[0], &count[1]))
		return count
	}
	command := workitemmodel.RecordNodeActionInput{
		Revision: review.ActionRevision, Attempt: review.Attempt, Action: "confirm",
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"交付记录"`)},
	}
	beforeEvents := eventCounts()
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), project.ID, nodeDependent.ID, "review", command)
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete_for_finish")
	blocked, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(actor), project.ID, nodeDependent.ID)
	must(t, err)
	nodeRecord, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, nodeDependent.ID)
	must(t, err)
	if !reflect.DeepEqual(blocked, started) || len(nodeRecord.Values["evidence"]) != 0 || eventCounts() != beforeEvents {
		t.Fatalf("blocked confirmation left node changes, form values or events: before=%+v after=%+v", started, blocked)
	}

	predecessor, err = updateStatus(predecessor, "reviewing")
	must(t, err)
	_, err = updateStatus(predecessor, "closed")
	must(t, err)
	_, err = updateStatus(startDependent, "reviewing")
	must(t, err)
	finished, err := updateStatus(finishDependent, "closed")
	must(t, err)
	finishedNode, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), project.ID, nodeDependent.ID, "review", command)
	must(t, err)
	if finished.Status != "closed" || finishedNode.Status != "released" || finishedNode.State != "completed" {
		t.Fatalf("completed predecessor did not release its dependents: status=%+v node=%+v", finished, finishedNode)
	}

	migrationPredecessor := createStatusTask("待同时迁移的前置任务")
	migrationDependent := createStatusTask("待完成的迁移任务")
	migrationSuccessor := createStatusTask("间接依赖的迁移任务")
	independentMigration := createStatusTask("不依赖其他任务的迁移")
	addFinishDependency(migrationDependent, migrationPredecessor)
	addFinishDependency(migrationSuccessor, migrationDependent)
	beforeAdoption, err := repo.Definition.Config(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	v2Config := *v1.Definition
	v2Config.Workflows[1].Name = "新版缺陷流程"
	reviseWorkflow(&v2Config.Workflows[1])
	v2 := publishPlanTemplate(t, repo, actor, space.ID, v2Config)
	adopted, err := adoptPlanDefinition(ctx, repo, actor, project.ID, beforeAdoption.Revision, *v2.Definition)
	must(t, err)
	input := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{
			{RecordID: migrationDependent.ID, ExpectedRevision: currentWorkItemRevision(t, repo, actor, project.ID, migrationDependent.ID), TargetStatusID: "closed"},
		},
	}
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(actor), project.ID, input)
	must(t, err)
	if preview.CanApply || !slices.ContainsFunc(preview.Items[0].Issues, func(issue configmodel.ConfigurationIssue) bool {
		return issue.Code == "task_predecessors_incomplete_for_finish"
	}) {
		t.Fatalf("workflow migration allowed early completion: %+v", preview)
	}
	input.Records = []workitemmodel.RecordWorkflowMigrationRecordInput{
		{RecordID: migrationSuccessor.ID, ExpectedRevision: currentWorkItemRevision(t, repo, actor, project.ID, migrationSuccessor.ID), TargetStatusID: "closed"},
		input.Records[0],
		{RecordID: migrationPredecessor.ID, ExpectedRevision: currentWorkItemRevision(t, repo, actor, project.ID, migrationPredecessor.ID), TargetStatusID: "closed"},
		{RecordID: independentMigration.ID, ExpectedRevision: currentWorkItemRevision(t, repo, actor, project.ID, independentMigration.ID), TargetStatusID: "closed"},
	}
	preview, err = repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(actor), project.ID, input)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("migration failed to use predecessor's planned completion: %+v", preview)
	}
	editedTitle := "前置任务在预览后更新"
	editedPredecessor, err := repo.WorkItems.UpdateWorkItem(ctx, workItemActor(actor), project.ID, migrationPredecessor.ID, workitemmodel.UpdateWorkItemInput{
		Revision: input.Records[2].ExpectedRevision, Title: &editedTitle,
	})
	must(t, err)
	partial, err := repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(actor), project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(partial.Items) != 1 || partial.Items[0].ID != independentMigration.ID || partial.Items[0].Status != "closed" ||
		len(partial.Outcomes) != 4 || partial.Outcomes[3].Status != "migrated" {
		t.Fatalf("an independent selected migration should complete despite stale dependencies: %+v", partial)
	}
	for i, code := range []string{"task_predecessors_incomplete_for_finish", "task_predecessors_incomplete_for_finish", "stale_revision"} {
		if partial.Outcomes[i].Status != "skipped" || len(partial.Outcomes[i].Issues) != 1 || partial.Outcomes[i].Issues[0].Code != code {
			t.Fatalf("selected dependency did not block the outcome: %+v", partial)
		}
	}
	input.Records = input.Records[:3]
	input.Records[2].ExpectedRevision = editedPredecessor.WorkItemRevision
	preview, err = repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(actor), project.ID, input)
	must(t, err)
	migrated, err := repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(actor), project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(migrated.Items) != 3 || slices.ContainsFunc(migrated.Items, func(item workitemmodel.Record) bool { return item.Status != "closed" }) {
		t.Fatalf("batch did not complete the selected task dependency chain atomically: %+v", migrated)
	}
}
