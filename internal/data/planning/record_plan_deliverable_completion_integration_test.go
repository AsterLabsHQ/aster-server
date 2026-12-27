package planning_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPlanDeliverableCompletionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	last := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "交付物完成条件")
	must(t, err)

	const requiredNode = "required-node"
	const optionalNode = "optional-node"
	const requiredTask = "required-task"
	const optionalTask = "optional-task"
	const requiredNodeTask = "required-node-task"
	bindings := func(requiredID, optionalID, title string) *configmodel.ProjectPlanDeliverables {
		return &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{
			{ID: requiredID, TargetTypeID: "artifact", Title: title, RequireCompletion: true},
			{ID: optionalID, TargetTypeID: "artifact", Title: "可选材料"},
		}}
	}
	statuses := []configmodel.WorkflowStatus{{ID: "pending", Name: "待处理", Category: "todo"},
		{ID: "active", Name: "进行中", Category: "in_progress"}, {ID: "accepted", Name: "已完成", Category: "done"}}
	linearStatuses := []configmodel.WorkflowStatus{statuses[0], statuses[2]}
	transitions := []configmodel.ProjectWorkflowTransition{{From: "pending", To: "accepted"}, {From: "accepted", To: "pending"}}
	configuration := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "review", Key: "review", Name: "评审事项", RoleIDs: []string{"reviewer"}, WorkflowIDs: []string{"review-flow"}, DefaultWorkflowID: "review-flow"},
			{ID: "task", Key: "task", Name: "交付任务", IsTask: true, WorkflowIDs: []string{"task-flow"}, DefaultWorkflowID: "task-flow",
				PlanDeliverables: bindings(requiredTask, optionalTask, "内部任务交付物")},
			{ID: "done-task", Key: "done-task", Name: "直接完成任务", IsTask: true, WorkflowIDs: []string{"done-task-flow"}, DefaultWorkflowID: "done-task-flow",
				PlanDeliverables: bindings("required-done-task", "optional-done-task", "直接完成任务的必需材料")},
			{ID: "node-task", Key: "node-task", Name: "节点流任务", IsTask: true, RoleIDs: []string{"reviewer"},
				WorkflowIDs: []string{"node-task-flow"}, DefaultWorkflowID: "node-task-flow",
				PlanDeliverables: bindings(requiredNodeTask, "optional-node-task", "节点流任务的必需材料")},
			{ID: "artifact", Key: "artifact", Name: "交付物", Visibility: "participants", WorkflowIDs: []string{"artifact-flow"}, DefaultWorkflowID: "artifact-flow"},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审人", Multiple: true}},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "review-flow", Key: "review-flow", Name: "会签流程", InitialStatusID: "pending", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "review", InProgressStatusID: "active", CompletedStatusID: "accepted",
					Nodes: []configmodel.ProjectWorkflowNode{{ID: "review", Name: "会签", Completion: "all", RoleIDs: []string{"reviewer"},
						PlanDeliverables: bindings(requiredNode, optionalNode, "内部节点评审证据")}}}},
			{ID: "task-flow", Key: "task-flow", Name: "任务状态流", InitialStatusID: "pending", Statuses: linearStatuses, Transitions: transitions},
			{ID: "done-task-flow", Key: "done-task-flow", Name: "初始化为已完成", InitialStatusID: "accepted", Statuses: linearStatuses, Transitions: transitions},
			{ID: "node-task-flow", Key: "node-task-flow", Name: "任务节点流", InitialStatusID: "pending", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "work", InProgressStatusID: "active", CompletedStatusID: "accepted",
					Nodes: []configmodel.ProjectWorkflowNode{{ID: "work", Name: "处理", Completion: "any", RoleIDs: []string{"reviewer"}}}}},
			{ID: "artifact-flow", Key: "artifact-flow", Name: "交付物状态流", InitialStatusID: "pending", Statuses: linearStatuses, Transitions: transitions},
		},
	}
	release := publishPlanTemplate(t, repo, admin, space.ID, configuration)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "交付物完成条件项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, member := range []testworld.Actor{first, last} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	source, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "review", Title: "双人会签",
		RoleAssignments: map[string][]string{"reviewer": {first.MemberID, last.MemberID}}}, "")
	must(t, err)
	task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", OwnerID: source.ID, Title: "提交任务"}, "")
	must(t, err)
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, source.ID)
	must(t, err)
	artifact := func(bindingID string) workitemmodel.Record {
		t.Helper()
		for _, row := range plan.Rows {
			for _, item := range row.GeneratedDeliverables {
				if item.BindingID == bindingID {
					record, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, item.RecordID)
					must(t, err)
					return record
				}
			}
		}
		t.Fatalf("generated binding %s was not stored", bindingID)
		return workitemmodel.Record{}
	}
	transition := func(record workitemmodel.Record, status string) workitemmodel.Record {
		t.Helper()
		updated, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return updated
	}
	eventCount := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&count))
		return count
	}
	assertGateError := func(err error, private workitemmodel.Record) {
		t.Helper()
		requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
		if strings.Contains(err.Error(), private.Title) || strings.Contains(err.Error(), private.ID) {
			t.Fatalf("completion error disclosed an inaccessible deliverable: %v", err)
		}
	}
	creationCounts := func() [3]int {
		t.Helper()
		var counts [3]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM record_plan_generated_deliverables WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2))`,
			admin.TenantID, project.ID).Scan(&counts[0], &counts[1], &counts[2]))
		return counts
	}
	beforeCreation := creationCounts()
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "done-task", OwnerID: source.ID, Title: "初始即完成的任务"}, "")
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	if after := creationCounts(); after != beforeCreation {
		t.Fatalf("blocked creation left records, deliverable provenance or events: before=%v after=%v", beforeCreation, after)
	}

	nodeArtifact := artifact(requiredNode)
	_, err = repo.WorkItems.Record(ctx, workItemActor(last), project.ID, nodeArtifact.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertHiddenPayload := func(value any) {
		t.Helper()
		projected, err := json.Marshal(value)
		must(t, err)
		if strings.Contains(string(projected), nodeArtifact.Title) || strings.Contains(string(projected), `"generate":`) {
			t.Fatal("member projection disclosed a hidden generated deliverable definition")
		}
	}
	workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(last), project.ID)
	must(t, err)
	assertHiddenPayload(workspace)
	draft := readProjectDefinition(t, repo, admin, project.ID)
	authoring, err := json.Marshal(draft)
	must(t, err)
	if !strings.Contains(string(authoring), nodeArtifact.Title) {
		t.Fatal("space administrators lost access to the editable generation configuration")
	}
	nodeFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(first), project.ID, source.ID)
	must(t, err)
	assertHiddenPayload(nodeFlow)
	started := requireNodeState(t, nodeFlow, "review", "active")
	confirmed, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(first), project.ID, source.ID, "review", workitemmodel.RecordNodeActionInput{
		Revision: started.ActionRevision, Attempt: started.Attempt, Action: "confirm",
	})
	must(t, err)
	assertHiddenPayload(confirmed)
	partial := requireNodeState(t, confirmed, "review", "active")
	if !slices.Equal(partial.ConfirmedMemberIDs, []string{first.MemberID}) {
		t.Fatalf("partial confirmation did not persist: %+v", partial)
	}
	finalVote := workitemmodel.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo.Nodes, last, project.ID, source.ID, "review"), Attempt: partial.Attempt, Action: "confirm"}
	events := eventCount()
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(last), project.ID, source.ID, "review", finalVote)
	assertGateError(err, nodeArtifact)
	blocked, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(last), project.ID, source.ID)
	must(t, err)
	current := requireNodeState(t, blocked, "review", "active")
	if blocked.Revision != confirmed.Revision || blocked.Status != confirmed.Status || !slices.Equal(current.ConfirmedMemberIDs, partial.ConfirmedMemberIDs) || eventCount() != events {
		t.Fatalf("blocked final vote changed the record or its outbox: %+v", current)
	}
	transition(nodeArtifact, "accepted")
	completed, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(last), project.ID, source.ID, "review", finalVote)
	must(t, err)
	assertHiddenPayload(completed)
	requireNodeState(t, completed, "review", "completed")
	if completed.Status != "accepted" || artifact(optionalNode).Status != "pending" {
		t.Fatalf("an optional deliverable unexpectedly held the review: %+v", completed)
	}

	taskArtifact := artifact(requiredTask)
	_, err = repo.WorkItems.Record(ctx, workItemActor(last), project.ID, taskArtifact.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertTaskBlocked := func() {
		t.Helper()
		events := eventCount()
		done := "accepted"
		_, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(last), project.ID, task.ID, workitemtx.UpdateRecordTxInput{Revision: task.Revision, Status: &done})
		assertGateError(err, taskArtifact)
		unchanged, err := repo.WorkItems.Record(ctx, workItemActor(last), project.ID, task.ID)
		must(t, err)
		if unchanged.Status != task.Status || unchanged.Revision != task.Revision || eventCount() != events {
			t.Fatalf("blocked task completion changed the record or its outbox: %+v", unchanged)
		}
	}
	assertTaskBlocked()
	taskArtifact = transition(taskArtifact, "accepted")
	taskArtifact, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, taskArtifact.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, taskArtifact.ID), true)
	must(t, err)
	assertTaskBlocked()
	taskArtifact, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, taskArtifact.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, taskArtifact.ID), false)
	must(t, err)
	task = transition(task, "accepted")
	if artifact(optionalTask).Status != "pending" {
		t.Fatal("the task's optional deliverable changed status")
	}
	task = transition(task, "pending")
	taskArtifact = transition(taskArtifact, "pending")
	assertTaskBlocked()
	taskArtifact = transition(taskArtifact, "accepted")
	_, err = db.ExecContext(ctx, `DELETE FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,binding_id)=($1,$2,$3,$4)`, admin.TenantID, project.ID, task.ID, requiredTask)
	must(t, err)
	assertTaskBlocked()

	nodeTask, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "node-task", OwnerID: source.ID, Title: "节点流任务",
		RoleAssignments: map[string][]string{"reviewer": {last.MemberID}}}, "")
	must(t, err)
	plan, err = repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, source.ID)
	must(t, err)
	nodeTaskArtifact := artifact(requiredNodeTask)
	taskFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(last), project.ID, nodeTask.ID)
	must(t, err)
	work := requireNodeState(t, taskFlow, "work", "active")
	lastTaskVote := workitemmodel.RecordNodeActionInput{Revision: work.ActionRevision, Attempt: work.Attempt, Action: "confirm"}
	events = eventCount()
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(last), project.ID, nodeTask.ID, "work", lastTaskVote)
	assertGateError(err, nodeTaskArtifact)
	taskFlowBlocked, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(last), project.ID, nodeTask.ID)
	must(t, err)
	requireNodeState(t, taskFlowBlocked, "work", "active")
	if taskFlowBlocked.Revision != taskFlow.Revision || taskFlowBlocked.Status != taskFlow.Status || eventCount() != events {
		t.Fatalf("task's blocked last node changed the record or its outbox: %+v", taskFlowBlocked)
	}
	transition(nodeTaskArtifact, "accepted")
	taskFlowDone, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(last), project.ID, nodeTask.ID, "work", lastTaskVote)
	must(t, err)
	requireNodeState(t, taskFlowDone, "work", "completed")
	if taskFlowDone.Status != "accepted" {
		t.Fatalf("task with completed required deliverables did not finish: %+v", taskFlowDone)
	}
}
