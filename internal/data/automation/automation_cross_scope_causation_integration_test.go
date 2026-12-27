package automation_test

import (
	"database/sql"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"strings"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

const (
	causeTaskKind   = "deployment"
	causeTaskFlow   = "deployment-flow"
	causeReviewKind = "review"
	causeReviewTask = "review-task"
	causePlanKind   = "plan"
	causeReviewFlow = "review-flow"
	causeProofKind  = "proof"
	causeProofNode  = "verify"
	causeUpstream   = "complete-deployment"
	causeDownstream = "follow-verification"
)

type crossScopeCauseFixture struct {
	world *projectfixture.World
	db    *sql.DB
	owner testworld.Actor
}

func planningActor(actor testworld.Actor) planningmodel.Actor {
	return planningmodel.Actor{Subject: actorSubject(actor), RequestID: actor.RequestID}
}

func newCrossScopeCauseFixture(t *testing.T) crossScopeCauseFixture {
	t.Helper()
	db := pgfixture.Open(t, t.Context())
	return crossScopeCauseFixture{world: projectfixture.New(db), db: db, owner: testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}}
}

func (f crossScopeCauseFixture) release(t *testing.T, name string) (string, configmodel.Template) {
	t.Helper()
	space, err := f.world.Definition.CreateSpace(t.Context(), definitionActor(f.owner), name)
	must(t, err)
	statuses := []configmodel.WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"},
		{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "完成", Category: "done"}}
	release, err := projectfixture.PublishTemplate(t.Context(), f.world.Definition, definitionActor(f.owner), space.ID, configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: causeReviewKind, Key: causeReviewKind, Name: "验收", WorkflowIDs: []string{causeReviewFlow}, DefaultWorkflowID: causeReviewFlow, RoleIDs: []string{"lead"}},
			{ID: causeReviewTask, Key: causeReviewTask, Name: "验收任务", IsTask: true, WorkflowIDs: []string{causeReviewFlow}, DefaultWorkflowID: causeReviewFlow, RoleIDs: []string{"lead"}},
			{ID: causePlanKind, Key: causePlanKind, Name: "计划"},
			{ID: causeTaskKind, Key: causeTaskKind, Name: "部署", IsTask: true, WorkflowIDs: []string{causeTaskFlow}, DefaultWorkflowID: causeTaskFlow},
			{ID: causeProofKind, Key: causeProofKind, Name: "验收凭证", WorkflowIDs: []string{causeTaskFlow}, DefaultWorkflowID: causeTaskFlow},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: causeReviewFlow, Key: causeReviewFlow, Name: "验收流", InitialStatusID: "todo", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
					Nodes: []configmodel.ProjectWorkflowNode{
						{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"lead"}},
						{ID: causeProofNode, Name: "验收", Completion: "automatic", AutoCompleteOnDeliverables: true,
							PlanDeliverables: &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{
								{ID: "verification-proof", TargetTypeID: causeProofKind, Title: "验收凭证", RequireCompletion: true},
							}}},
					}, Edges: []configmodel.ProjectNodeEdge{{From: "prepare", To: causeProofNode}}}},
			{ID: causeTaskFlow, Key: causeTaskFlow, Name: "交付状态流", InitialStatusID: "active", Statuses: statuses[1:],
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "active", To: "done"}, {From: "done", To: "active"}}},
		},
	})
	must(t, err)
	return space.ID, release
}

func (f crossScopeCauseFixture) project(t *testing.T, spaceID string, template configmodel.Template, name string) definitionmodel.Project {
	t.Helper()
	project, err := f.world.Definition.CreateProject(t.Context(), definitionActor(f.owner), configmodel.CreateProjectInput{Name: name, SpaceID: spaceID, TemplateID: template.ID, TemplateRevision: template.Revision})
	must(t, err)
	return project
}

func (f crossScopeCauseFixture) rules(t *testing.T, upstream definitionmodel.Project, targetType string, targets ...definitionmodel.Project) {
	t.Helper()
	ctx := t.Context()
	credential := installStatusAutomationApp(t, f.world, f.owner, upstream)
	installationID := credential.Installation.ID
	_, err := f.world.Automation.PutAutomationRule(ctx, automationActor(f.owner), upstream.ID, causeUpstream, automationmodel.AutomationRuleInput{Name: "关闭部署", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: causeTaskKind},
		Actions: []automationmodel.AutomationAction{{Kind: "transition_status", WorkflowID: causeTaskFlow, FromStatusID: "active", ToStatusID: "done"}},
	})
	must(t, err)
	for _, target := range targets {
		_, err := f.world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(f.owner), f.owner.RequestID, installationID, target.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
		must(t, err)
		_, err = f.world.Automation.PutAutomationRule(ctx, automationActor(f.owner), target.ID, causeDownstream, automationmodel.AutomationRuleInput{Name: "独立验收后创建后续事项", InstallationID: installationID, Enabled: true,
			Trigger: automationmodel.AutomationTrigger{EventType: "work_item.node_completed", TypeID: targetType, WorkflowID: causeReviewFlow, NodeID: causeProofNode},
			Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: causeProofKind, Title: "独立验收后续事项"}},
		})
		must(t, err)
	}
}

func (f crossScopeCauseFixture) create(t *testing.T, project definitionmodel.Project, typeID, title string) workitemmodel.Record {
	t.Helper()
	input := workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title}
	if typeID == causeReviewKind {
		input.RoleAssignments = map[string][]string{"lead": {f.owner.MemberID}}
	}
	item, err := f.world.WorkItems.CreateWorkItem(t.Context(), workItemActor(f.owner), project.ID, input, "")
	must(t, err)
	return item
}

func (f crossScopeCauseFixture) nodeState(t *testing.T, project definitionmodel.Project, record workitemmodel.Record, node, state string) workitemmodel.RecordNodeFlow {
	t.Helper()
	flow, err := f.world.Nodes.RecordNodeFlow(t.Context(), workItemActor(f.owner), project.ID, record.ID)
	must(t, err)
	attempt := requireNodeState(t, flow, node, state)
	if node == causeProofNode && len(attempt.ConfirmedMemberIDs) != 0 {
		t.Fatalf("system node had a synthetic member vote: %+v", attempt)
	}
	return flow
}

func (f crossScopeCauseFixture) activate(t *testing.T, project definitionmodel.Project, review workitemmodel.Record) {
	t.Helper()
	flow := f.nodeState(t, project, review, "prepare", "active")
	_, err := f.world.Nodes.ActOnRecordNode(t.Context(), workItemActor(f.owner), project.ID, review.ID, "prepare", workitemmodel.RecordNodeActionInput{Revision: requireNodeState(t, flow, "prepare", "active").ActionRevision, Attempt: 1, Action: "confirm"})
	must(t, err)
	f.nodeState(t, project, review, causeProofNode, "active")
}

func (f crossScopeCauseFixture) closeProof(t *testing.T, project definitionmodel.Project, review workitemmodel.Record) {
	t.Helper()
	ctx := t.Context()
	plan, err := f.world.Planning.RecordPlan(ctx, planningActor(f.owner), project.ID, review.ID)
	must(t, err)
	for _, row := range plan.Rows {
		if row.NodeID == causeProofNode && len(row.GeneratedDeliverables) == 1 {
			proof, err := f.world.WorkItems.Record(ctx, workItemActor(f.owner), project.ID, row.GeneratedDeliverables[0].RecordID)
			must(t, err)
			f.complete(t, project, proof, false)
			return
		}
	}
	t.Fatal("missing generated node deliverable")
}

func (f crossScopeCauseFixture) complete(t *testing.T, project definitionmodel.Project, record workitemmodel.Record, automated bool) string {
	t.Helper()
	ctx := t.Context()
	if !automated {
		done := "done"
		_, err := f.world.WorkItems.UpdateRecord(ctx, workItemActor(f.owner), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &done})
		must(t, err)
		return ""
	}
	title := "等待自动化结束的部署"
	_, err := f.world.WorkItems.UpdateRecord(ctx, workItemActor(f.owner), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Title: &title})
	must(t, err)
	drainAutomation(t, ctx, f.world)
	runs, err := f.world.Automation.ListAutomationRuns(ctx, automationActor(f.owner), project.ID, causeUpstream, automationmodel.RecordPageQuery{})
	must(t, err)
	for _, run := range runs.Items {
		if run.Status == "succeeded" && run.SourceRecordID == record.ID && run.ResultRecordID == record.ID {
			result, err := f.world.WorkItems.Record(ctx, workItemActor(f.owner), project.ID, record.ID)
			must(t, err)
			if result.Status != "done" {
				t.Fatalf("upstream rule did not finish the task: %+v", result)
			}
			return run.ID
		}
	}
	t.Fatalf("upstream transition did not succeed: %+v", runs.Items)
	return ""
}

func (f crossScopeCauseFixture) assertCompletion(t *testing.T, project definitionmodel.Project, review workitemmodel.Record, originProject, originRun string) {
	t.Helper()
	ctx := t.Context()
	if flow := f.nodeState(t, project, review, causeProofNode, "completed"); flow.Status != "done" {
		t.Fatalf("cross-scope proof did not finish the entire review: %+v", flow)
	}
	var eventID, causeProject, causeRun, actor, raw, customer, trigger string
	var safeActor bool
	must(t, f.db.QueryRowContext(ctx, `SELECT a.id, COALESCE(a.caused_by_automation_project_id,''), COALESCE(a.caused_by_automation_run_id,''),
		o.payload #>> '{actor,kind}', o.payload::text, COALESCE(o.customer_payload::text,''), COALESCE(o.customer_payload #>> '{data,completionTrigger}',''),
		a.actor_automation_run_id IS NULL AND a.actor_member_id IS NULL AND a.actor_installation_id IS NULL AND a.actor_cross_space_sync_job_id IS NULL
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id) = ($1,$2,$3) AND a.event_type = 'work_item.node_completed' AND a.details->>'nodeId'=$4`,
		f.owner.TenantID, project.ID, review.ID, causeProofNode).
		Scan(&eventID, &causeProject, &causeRun, &actor, &raw, &customer, &trigger, &safeActor))
	if causeProject != originProject || causeRun != originRun || actor != "system" || trigger != "deliverables" || !safeActor ||
		(originRun != "" && (strings.Contains(raw, originRun) || strings.Contains(customer, originRun) ||
			strings.Contains(raw, originProject) || strings.Contains(customer, originProject))) {
		t.Fatalf("incorrect system actor, provenance or event privacy: actor=%s cause=%s/%s expected=%s/%s trigger=%s safe=%t",
			actor, causeProject, causeRun, originProject, originRun, trigger, safeActor)
	}
	preview, err := f.world.Automation.PreviewAutomationRule(ctx, automationActor(f.owner), project.ID, causeDownstream, automationmodel.AutomationPreviewInput{EventID: eventID})
	if originRun != "" {
		requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
	} else {
		must(t, err)
		if preview.Status != "would_apply" || preview.SourceRecordID != review.ID {
			t.Fatalf("independent system completion was not eligible for automation: %+v", preview)
		}
	}
	runs, err := f.world.Automation.ListAutomationRuns(ctx, automationActor(f.owner), project.ID, causeDownstream, automationmodel.RecordPageQuery{})
	must(t, err)
	count := 0
	for _, run := range runs.Items {
		if run.SourceRecordID == review.ID {
			count++
			if run.EventID != eventID || run.Status != "succeeded" {
				t.Fatalf("unexpected downstream automation receipt: %+v", run)
			}
		}
	}
	if (originRun != "" && count != 0) || (originRun == "" && count != 1) {
		t.Fatalf("downstream received %d runs from completion %s with cause %q", count, eventID, originRun)
	}
}

func TestAutomationCausationAcrossProjectFinishChainOnPostgres(t *testing.T) {
	f := newCrossScopeCauseFixture(t)
	spaceID, revision := f.release(t, "跨项目自动化因果")
	source := f.project(t, spaceID, revision, "原始部署")
	middle := f.project(t, spaceID, revision, "首次验收")
	target := f.project(t, spaceID, revision, "二次验收")
	f.rules(t, source, causeReviewKind, middle, target)
	for _, tc := range []struct {
		name      string
		automated bool
	}{{"automated upstream", true}, {"member upstream", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			origin := f.create(t, source, causeTaskKind, "上游部署")
			first, second := f.create(t, middle, causeReviewKind, "一次验收"), f.create(t, target, causeReviewKind, "二次验收")
			addDependency := func(receiverProject definitionmodel.Project, receiver workitemmodel.Record, originProject definitionmodel.Project, originRecord workitemmodel.Record, activityID string) {
				t.Helper()
				f.nodeState(t, receiverProject, receiver, causeProofNode, "active")
				_, err := f.world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(f.owner), receiverProject.ID, receiver.ID, planningmodel.UpdateCrossProjectPlanDependencyInput{
					TargetID: "node:" + receiver.ID + ":" + causeProofNode, Revision: planActivityRevision(t, f.world, f.owner, receiverProject.ID, receiver.ID, "node:"+receiver.ID+":"+causeProofNode), Kind: "finish_to_finish",
					Predecessor: planningmodel.CrossProjectPlanEndpoint{ProjectID: originProject.ID, RootRecordID: originRecord.ID, ActivityID: activityID},
				})
				must(t, err)
			}
			f.activate(t, middle, first)
			f.activate(t, target, second)
			addDependency(middle, first, source, origin, "record:"+origin.ID)
			addDependency(target, second, middle, first, "node:"+first.ID+":"+causeProofNode)
			f.closeProof(t, middle, first)
			f.closeProof(t, target, second)
			originRun := f.complete(t, source, origin, tc.automated)
			f.nodeState(t, middle, first, causeProofNode, "active")
			f.nodeState(t, target, second, causeProofNode, "active")
			for range 2 {
				worked, err := f.world.Planning.RunNextCrossProjectNodeStart(ctx)
				must(t, err)
				if !worked {
					t.Fatal("one cross-project finish wake was lost")
				}
			}
			drainAutomation(t, ctx, f.world)
			var originProject string
			if tc.automated {
				originProject = source.ID
			}
			f.assertCompletion(t, middle, first, originProject, originRun)
			f.assertCompletion(t, target, second, originProject, originRun)
		})
	}
	t.Run("superseded automated finish wake uses the current member completion", func(t *testing.T) {
		ctx := t.Context()
		origin := f.create(t, source, causeTaskKind, "可重新开启的部署")
		receiver := f.create(t, middle, causeReviewKind, "等待部署后才开始验收")
		_, err := f.world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(f.owner), middle.ID, receiver.ID, planningmodel.UpdateCrossProjectPlanDependencyInput{
			TargetID: "node:" + receiver.ID + ":" + causeProofNode, Revision: planActivityRevision(t, f.world, f.owner, middle.ID, receiver.ID, "node:"+receiver.ID+":"+causeProofNode), Kind: "finish_to_start",
			Predecessor: planningmodel.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: origin.ID, ActivityID: "record:" + origin.ID},
		})
		must(t, err)
		before := f.nodeState(t, middle, receiver, "prepare", "active")
		_, err = f.world.Nodes.ActOnRecordNode(ctx, workItemActor(f.owner), middle.ID, receiver.ID, "prepare", workitemmodel.RecordNodeActionInput{Revision: requireNodeState(t, before, "prepare", "active").ActionRevision, Attempt: 1, Action: "confirm"})
		must(t, err)
		f.closeProof(t, middle, receiver)
		f.nodeState(t, middle, receiver, causeProofNode, "waiting")
		f.complete(t, source, origin, true)
		var oldJob int64
		must(t, f.db.QueryRowContext(ctx, `SELECT id FROM cross_project_node_start_jobs WHERE (tenant_id,project_id,record_id)=($1,$2,$3)
			ORDER BY ready_at,id LIMIT 1`, f.owner.TenantID, middle.ID, receiver.ID).Scan(&oldJob))
		origin, err = f.world.WorkItems.Record(ctx, workItemActor(f.owner), source.ID, origin.ID)
		must(t, err)
		active := "active"
		reopened, err := f.world.WorkItems.UpdateRecord(ctx, workItemActor(f.owner), source.ID, origin.ID, workitemtx.UpdateRecordTxInput{Revision: origin.Revision, Status: &active})
		must(t, err)
		f.complete(t, source, reopened, false)
		f.nodeState(t, middle, receiver, causeProofNode, "waiting")
		worked, err := f.world.Planning.RunNextCrossProjectNodeStart(ctx)
		must(t, err)
		var oldJobPresent bool
		must(t, f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM cross_project_node_start_jobs WHERE id=$1)`, oldJob).Scan(&oldJobPresent))
		if !worked || oldJobPresent {
			t.Fatal("first worker call did not consume the superseded automated wake")
		}
		var cleanActivation bool
		must(t, f.db.QueryRowContext(ctx, `SELECT a.caused_by_automation_project_id IS NULL AND a.caused_by_automation_run_id IS NULL
			AND o.payload #>> '{actor,kind}'='system' FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
			WHERE (a.tenant_id,a.project_id,a.resource_id) = ($1,$2,$3) AND a.event_type='work_item.node_activated'
			AND a.details->>'nodeId'=$4 AND a.details->>'attempt'='1'`, f.owner.TenantID, middle.ID, receiver.ID, causeProofNode).Scan(&cleanActivation))
		if !cleanActivation {
			t.Fatal("activation inherited automation attribution from a superseded status occurrence")
		}
		drainAutomation(t, ctx, f.world)
		f.assertCompletion(t, middle, receiver, "", "")
	})
}

func TestAutomationCausationThroughLocalTaskDependencyOnPostgres(t *testing.T) {
	f := newCrossScopeCauseFixture(t)
	ctx := t.Context()
	space, revision := f.release(t, "自动化与本地任务依赖")
	source := f.project(t, space, revision, "部署项目")
	target := f.project(t, space, revision, "验收项目")
	f.rules(t, source, causeReviewTask, target)
	upstream := f.create(t, source, causeTaskKind, "部署")
	plan := f.create(t, target, causePlanKind, "验收计划")
	createTask := func(title string) workitemmodel.Record {
		t.Helper()
		item, err := f.world.WorkItems.CreateWorkItem(ctx, workItemActor(f.owner), target.ID, workitemmodel.CreateWorkItemInput{
			Title: title, TypeID: causeReviewTask, OwnerID: plan.ID, RoleAssignments: map[string][]string{"lead": {f.owner.MemberID}},
		}, "")
		must(t, err)
		f.activate(t, target, item)
		return item
	}
	first, second := createTask("等待外部部署的前置任务"), createTask("等待本地前置任务的验收任务")
	f.nodeState(t, target, first, causeProofNode, "active")
	_, err := f.world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(f.owner), target.ID, first.ID, planningmodel.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + first.ID + ":" + causeProofNode, Revision: planActivityRevision(t, f.world, f.owner, target.ID, first.ID, "node:"+first.ID+":"+causeProofNode), Kind: "finish_to_finish",
		Predecessor: planningmodel.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	})
	must(t, err)
	f.nodeState(t, target, second, causeProofNode, "active")
	_, err = f.world.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(f.owner), target.ID, plan.ID, second.ID, planningmodel.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevision(t, f.world, f.owner, target.ID, plan.ID, "record:"+second.ID), Set: []planningmodel.TaskDependency{{PredecessorID: first.ID, Kind: "finish_to_finish"}},
	})
	must(t, err)
	f.closeProof(t, target, second)
	f.closeProof(t, target, first)
	f.nodeState(t, target, first, causeProofNode, "active")
	f.nodeState(t, target, second, causeProofNode, "active")
	upstreamRun := f.complete(t, source, upstream, true)
	worked, err := f.world.Planning.RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if !worked {
		t.Fatal("upstream automation did not enqueue a cross-project finish wake")
	}
	drainAutomation(t, ctx, f.world)
	f.assertCompletion(t, target, first, source.ID, upstreamRun)
	f.assertCompletion(t, target, second, source.ID, upstreamRun)
}

func TestAutomationCausationAtMixedScopeStartGateOnPostgres(t *testing.T) {
	f := newCrossScopeCauseFixture(t)
	space, revision := f.release(t, "跨域前置条件汇合")
	source := f.project(t, space, revision, "部署项目")
	target := f.project(t, space, revision, "验收项目")
	f.rules(t, source, causeReviewKind, target)
	exercise := func(t *testing.T, proofReady bool) {
		t.Helper()
		ctx := t.Context()
		automated := f.create(t, source, causeTaskKind, "自动完成的远程前置")
		manual := f.create(t, source, causeTaskKind, "人工完成的远程前置")
		receiver := f.create(t, target, causeReviewKind, "等待本地与远程前置的验收")
		local, err := f.world.WorkItems.CreateWorkItem(ctx, workItemActor(f.owner), target.ID, workitemmodel.CreateWorkItemInput{
			Title: "等待人工远程前置的本地任务", TypeID: causeReviewTask, OwnerID: receiver.ID, RoleAssignments: map[string][]string{"lead": {f.owner.MemberID}},
		}, "")
		must(t, err)
		f.activate(t, target, local)
		f.nodeState(t, target, local, causeProofNode, "active")
		_, err = f.world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(f.owner), target.ID, local.ID, planningmodel.UpdateCrossProjectPlanDependencyInput{
			TargetID: "node:" + local.ID + ":" + causeProofNode, Revision: planActivityRevision(t, f.world, f.owner, target.ID, local.ID, "node:"+local.ID+":"+causeProofNode), Kind: "finish_to_finish",
			Predecessor: planningmodel.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: manual.ID, ActivityID: "record:" + manual.ID},
		})
		must(t, err)
		targetNode := "node:" + receiver.ID + ":" + causeProofNode
		prepare := f.nodeState(t, target, receiver, "prepare", "active")
		dependency, err := f.world.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(f.owner), target.ID, receiver.ID, planningmodel.UpdateRecordPlanActivityDependenciesInput{
			TargetID: targetNode, Revision: planActivityRevision(t, f.world, f.owner, target.ID, receiver.ID, targetNode), Set: []planningmodel.PlanActivityDependency{{PredecessorID: "record:" + local.ID, Kind: "finish_to_start"}},
		})
		must(t, err)
		_, err = f.world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(f.owner), target.ID, receiver.ID, planningmodel.UpdateCrossProjectPlanDependencyInput{
			TargetID: targetNode, Revision: dependency.ActivityRevision, Kind: "finish_to_start",
			Predecessor: planningmodel.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: automated.ID, ActivityID: "record:" + automated.ID},
		})
		must(t, err)
		_, err = f.world.Nodes.ActOnRecordNode(ctx, workItemActor(f.owner), target.ID, receiver.ID, "prepare", workitemmodel.RecordNodeActionInput{Revision: requireNodeState(t, prepare, "prepare", "active").ActionRevision, Attempt: 1, Action: "confirm"})
		must(t, err)
		f.closeProof(t, target, local)
		f.nodeState(t, target, receiver, causeProofNode, "waiting")
		if proofReady {
			f.closeProof(t, target, receiver)
			f.nodeState(t, target, receiver, causeProofNode, "waiting")
		}
		upstreamRun := f.complete(t, source, automated, true)
		consumeWake := func() {
			t.Helper()
			worked, err := f.world.Planning.RunNextCrossProjectNodeStart(ctx)
			must(t, err)
			if !worked {
				t.Fatal("expected a cross-project wake")
			}
		}
		consumeWake()
		f.nodeState(t, target, local, causeProofNode, "active")
		f.nodeState(t, target, receiver, causeProofNode, "waiting")
		f.complete(t, source, manual, false)
		consumeWake()
		f.nodeState(t, target, local, causeProofNode, "completed")
		var cleanIntermediate bool
		must(t, f.db.QueryRowContext(ctx, `SELECT caused_by_automation_project_id IS NULL AND caused_by_automation_run_id IS NULL
		FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND event_type='work_item.node_completed' AND details->>'nodeId'=$4`,
			f.owner.TenantID, target.ID, local.ID, causeProofNode).Scan(&cleanIntermediate))
		if !cleanIntermediate {
			t.Fatal("intermediate completion inherited an unrelated remote run")
		}
		var causeProject, causeRun, actor string
		must(t, f.db.QueryRowContext(ctx, `SELECT COALESCE(a.caused_by_automation_project_id,''), COALESCE(a.caused_by_automation_run_id,''), o.payload #>> '{actor,kind}'
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3)
		AND a.event_type='work_item.node_activated' AND a.details->>'nodeId'=$4`,
			f.owner.TenantID, target.ID, receiver.ID, causeProofNode).Scan(&causeProject, &causeRun, &actor))
		if causeProject != source.ID || causeRun != upstreamRun || actor != "system" {
			t.Fatalf("mixed start gate lost automation provenance: cause=%s/%s actor=%s", causeProject, causeRun, actor)
		}
		if !proofReady {
			f.nodeState(t, target, receiver, causeProofNode, "active")
			f.closeProof(t, target, receiver)
		}
		drainAutomation(t, ctx, f.world)
		if proofReady {
			f.assertCompletion(t, target, receiver, source.ID, upstreamRun)
		} else {
			f.assertCompletion(t, target, receiver, "", "")
		}
	}
	t.Run("ready proof completes in the synthetic wake", func(t *testing.T) { exercise(t, true) })
	t.Run("later member proof starts a new root", func(t *testing.T) { exercise(t, false) })
}

func TestAutomationCausationFromCrossSpacePrerequisiteOnPostgres(t *testing.T) {
	f := newCrossScopeCauseFixture(t)
	crossSpace := f.world.CrossSpace
	actor := crossspacemodel.Actor{TenantID: f.owner.TenantID, MemberID: f.owner.MemberID, RequestID: f.owner.RequestID}
	ctx := t.Context()
	sourceSpace, sourceRevision := f.release(t, "源空间因果")
	targetSpace, targetRevision := f.release(t, "目标空间因果")
	source := f.project(t, sourceSpace, sourceRevision, "上游部署")
	target := f.project(t, targetSpace, targetRevision, "跨空间验收")
	f.rules(t, source, causeReviewKind, target)
	const direction = crossspacemodel.CrossSpaceSyncSourceToTarget
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, actor, source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "部署依赖", ReverseName: "外部部署",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: causeTaskKind, WorkflowIDs: []string{causeTaskFlow}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: causeReviewKind, WorkflowIDs: []string{causeReviewFlow}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, actor, target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, actor, source.SpaceID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{causeTaskFlow}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, actor, target.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []crossspacemodel.CrossSpaceFlowRule{{Name: "确认部署后允许验收", Mode: crossspacemodel.CrossSpaceFlowPrerequisite,
			Source: crossspacemodel.CrossSpaceFlowSource{WorkflowID: causeTaskFlow, Kind: crossspacemodel.CrossSpaceFlowStatusTransition, FromStatusID: "active", ToStatusID: "done"},
			Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: causeReviewFlow, NodeID: causeProofNode}}},
	})
	must(t, err)
	for _, tc := range []struct {
		name      string
		automated bool
	}{{"automated proof after target arrival", true}, {"member proof after target arrival", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			origin := f.create(t, source, causeTaskKind, "上游部署")
			receiver := f.create(t, target, causeReviewKind, "跨空间验收")
			_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, actor, source.ID, origin.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
				RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: receiver.ID,
			})
			must(t, err)
			f.activate(t, target, receiver)
			f.closeProof(t, target, receiver)
			f.nodeState(t, target, receiver, causeProofNode, "active")
			originRun := f.complete(t, source, origin, tc.automated)
			var earlyTargetWake bool
			must(t, f.db.QueryRowContext(ctx, `SELECT target_event_id IS NOT NULL AND source_event_id IS NULL FROM cross_space_sync_jobs
				WHERE (tenant_id,target_project_id,target_record_id,target_node_id)=($1,$2,$3,$4) AND status='pending'
				ORDER BY next_attempt_at,created_at,tenant_id,id LIMIT 1`, f.owner.TenantID, target.ID, receiver.ID, causeProofNode).Scan(&earlyTargetWake))
			if !earlyTargetWake {
				t.Fatal("fixture must consume the earlier target-arrival wake before the upstream completion wake")
			}
			worked, err := f.world.CrossSpace.RunNextCrossSpaceSync(ctx)
			must(t, err)
			if !worked {
				t.Fatal("target-arrival wake was not consumed")
			}
			f.nodeState(t, target, receiver, causeProofNode, "completed")
			for range 3 {
				worked, err := f.world.CrossSpace.RunNextCrossSpaceSync(ctx)
				must(t, err)
				if !worked {
					break
				}
			}
			drainAutomation(t, ctx, f.world)
			var originProject string
			if tc.automated {
				originProject = source.ID
			}
			f.assertCompletion(t, target, receiver, originProject, originRun)
		})
	}
}
