package store_test

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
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
	*store.Store
	db    *sql.DB
	owner store.Principal
}

func newCrossScopeCauseFixture(t *testing.T) crossScopeCauseFixture {
	t.Helper()
	db := openProjectModelTestDB(t, t.Context())
	return crossScopeCauseFixture{Store: store.AttachCrossSpaceForTest(store.NewTestAutomationStore(db)), db: db, owner: store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}}
}

func (f crossScopeCauseFixture) release(t *testing.T, name string) (string, int64) {
	t.Helper()
	space, err := definitionServiceForTest(f.Store).CreateSpace(t.Context(), definitionActorForTest(f.owner), name)
	must(t, err)
	statuses := []store.WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"},
		{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "完成", Category: "done"}}
	release := publishDefinitionFixture(t, f.Store, f.owner, space.ID, store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: causeReviewKind, Key: causeReviewKind, Name: "验收", WorkflowIDs: []string{causeReviewFlow}, DefaultWorkflowID: causeReviewFlow, RoleIDs: []string{"lead"}},
			{ID: causeReviewTask, Key: causeReviewTask, Name: "验收任务", IsTask: true, WorkflowIDs: []string{causeReviewFlow}, DefaultWorkflowID: causeReviewFlow, RoleIDs: []string{"lead"}},
			{ID: causePlanKind, Key: causePlanKind, Name: "计划"},
			{ID: causeTaskKind, Key: causeTaskKind, Name: "部署", IsTask: true, WorkflowIDs: []string{causeTaskFlow}, DefaultWorkflowID: causeTaskFlow},
			{ID: causeProofKind, Key: causeProofKind, Name: "验收凭证", WorkflowIDs: []string{causeTaskFlow}, DefaultWorkflowID: causeTaskFlow},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Workflows: []store.ProjectWorkflow{
			{ID: causeReviewFlow, Key: causeReviewFlow, Name: "验收流", InitialStatusID: "todo", Statuses: statuses,
				NodeFlow: &store.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
					Nodes: []store.ProjectWorkflowNode{
						{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"lead"}},
						{ID: causeProofNode, Name: "验收", Completion: "automatic", AutoCompleteOnDeliverables: true,
							PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{
								{ID: "verification-proof", TargetTypeID: causeProofKind, Title: "验收凭证", RequireCompletion: true},
							}}},
					}, Edges: []store.ProjectNodeEdge{{From: "prepare", To: causeProofNode}}}},
			{ID: causeTaskFlow, Key: causeTaskFlow, Name: "交付状态流", InitialStatusID: "active", Statuses: statuses[1:],
				Transitions: []store.ProjectWorkflowTransition{{From: "active", To: "done"}, {From: "done", To: "active"}}},
		},
	})
	return space.ID, release.Revision
}

func (f crossScopeCauseFixture) project(t *testing.T, spaceID string, revision int64, name string) store.Project {
	t.Helper()
	project, err := createProjectFromDefinition(t.Context(), f.Store, f.owner, store.CreateProjectInput{Name: name, SpaceID: spaceID}, revision)
	must(t, err)
	return project
}

func (f crossScopeCauseFixture) rules(t *testing.T, upstream store.Project, targetType string, targets ...store.Project) {
	t.Helper()
	ctx := t.Context()
	credential := installStatusAutomationApp(t, f.Store, f.owner, upstream)
	installationID := credential.Installation.ID
	_, err := store.AutomationServiceForTest(f.Store).PutAutomationRule(ctx, store.AutomationActorForTest(f.owner), upstream.ID, causeUpstream, store.AutomationRuleInput{Name: "关闭部署", InstallationID: installationID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.updated", TypeID: causeTaskKind},
		Action:  store.AutomationAction{Kind: "transition_status", WorkflowID: causeTaskFlow, FromStatusID: "active", ToStatusID: "done"},
	})
	must(t, err)
	for _, target := range targets {
		_, err := openPlatformTestService(f.Store).SetApplicationProjectGrant(ctx, openPlatformSubject(f.owner), f.owner.RequestID, installationID, target.ID, "editor")
		must(t, err)
		_, err = store.AutomationServiceForTest(f.Store).PutAutomationRule(ctx, store.AutomationActorForTest(f.owner), target.ID, causeDownstream, store.AutomationRuleInput{Name: "独立验收后创建后续事项", InstallationID: installationID, Enabled: true,
			Trigger: store.AutomationTrigger{EventType: "work_item.node_completed", TypeID: targetType, WorkflowID: causeReviewFlow, NodeID: causeProofNode},
			Action:  store.AutomationAction{Kind: "create_record", TypeID: causeProofKind, Title: "独立验收后续事项"},
		})
		must(t, err)
	}
}

func (f crossScopeCauseFixture) create(t *testing.T, project store.Project, typeID, title string) store.Record {
	t.Helper()
	input := store.CreateRecordInput{TypeID: typeID, Title: title}
	if typeID == causeReviewKind {
		input.RoleAssignments = map[string][]string{"lead": {f.owner.MemberID}}
	}
	item, err := createRecordForTest(f.Store, t.Context(), f.owner, project.ID, input, "")
	must(t, err)
	return item
}

func (f crossScopeCauseFixture) nodeState(t *testing.T, project store.Project, record store.Record, node, state string) store.RecordNodeFlow {
	t.Helper()
	flow, err := f.RecordNodeFlow(t.Context(), f.owner, project.ID, record.ID)
	must(t, err)
	attempt := requireNodeState(t, flow, node, state)
	if node == causeProofNode && len(attempt.ConfirmedMemberIDs) != 0 {
		t.Fatalf("system node had a synthetic member vote: %+v", attempt)
	}
	return flow
}

func (f crossScopeCauseFixture) activate(t *testing.T, project store.Project, review store.Record) {
	t.Helper()
	flow := f.nodeState(t, project, review, "prepare", "active")
	_, err := f.ActOnRecordNode(t.Context(), f.owner, project.ID, review.ID, "prepare", store.RecordNodeActionInput{Revision: requireNodeState(t, flow, "prepare", "active").ActionRevision, Attempt: 1, Action: "confirm"})
	must(t, err)
	f.nodeState(t, project, review, causeProofNode, "active")
}

func (f crossScopeCauseFixture) closeProof(t *testing.T, project store.Project, review store.Record) {
	t.Helper()
	ctx := t.Context()
	plan, err := store.PlanningForTest(f.Store).RecordPlan(ctx, f.owner, project.ID, review.ID)
	must(t, err)
	for _, row := range plan.Rows {
		if row.NodeID == causeProofNode && len(row.GeneratedDeliverables) == 1 {
			proof, err := readWorkItemRecord(f.Store, ctx, f.owner, project.ID, row.GeneratedDeliverables[0].RecordID)
			must(t, err)
			f.complete(t, project, proof, false)
			return
		}
	}
	t.Fatal("missing generated node deliverable")
}

func (f crossScopeCauseFixture) complete(t *testing.T, project store.Project, record store.Record, automated bool) string {
	t.Helper()
	ctx := t.Context()
	if !automated {
		done := "done"
		_, err := updateRecordForTest(f.Store, ctx, f.owner, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &done})
		must(t, err)
		return ""
	}
	title := "等待自动化结束的部署"
	_, err := updateRecordForTest(f.Store, ctx, f.owner, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Title: &title})
	must(t, err)
	drainAutomation(t, ctx, f.Store)
	runs, err := store.AutomationServiceForTest(f.Store).ListAutomationRuns(ctx, store.AutomationActorForTest(f.owner), project.ID, causeUpstream, automationkit.RecordPageQuery{})
	must(t, err)
	for _, run := range runs.Items {
		if run.Status == "succeeded" && run.SourceRecordID == record.ID && run.ResultRecordID == record.ID {
			result, err := readWorkItemRecord(f.Store, ctx, f.owner, project.ID, record.ID)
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

func (f crossScopeCauseFixture) assertCompletion(t *testing.T, project store.Project, review store.Record, originProject, originRun string) {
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
	preview, err := store.AutomationServiceForTest(f.Store).PreviewAutomationRule(ctx, store.AutomationActorForTest(f.owner), project.ID, causeDownstream, automationkit.AutomationPreviewInput{EventID: eventID})
	if originRun != "" {
		requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
	} else {
		must(t, err)
		if preview.Status != "would_apply" || preview.SourceRecordID != review.ID {
			t.Fatalf("independent system completion was not eligible for automation: %+v", preview)
		}
	}
	runs, err := store.AutomationServiceForTest(f.Store).ListAutomationRuns(ctx, store.AutomationActorForTest(f.owner), project.ID, causeDownstream, automationkit.RecordPageQuery{})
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
			addDependency := func(receiverProject store.Project, receiver store.Record, originProject store.Project, originRecord store.Record, activityID string) {
				t.Helper()
				f.nodeState(t, receiverProject, receiver, causeProofNode, "active")
				_, err := store.PlanningForTest(f.Store).UpdateCrossProjectPlanDependency(ctx, f.owner, receiverProject.ID, receiver.ID, store.UpdateCrossProjectPlanDependencyInput{
					TargetID: "node:" + receiver.ID + ":" + causeProofNode, Revision: planActivityRevisionFixture(t, f.Store, f.owner, receiverProject.ID, receiver.ID, "node:"+receiver.ID+":"+causeProofNode), Kind: "finish_to_finish",
					Predecessor: store.CrossProjectPlanEndpoint{ProjectID: originProject.ID, RootRecordID: originRecord.ID, ActivityID: activityID},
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
				worked, err := store.PlanningForTest(f.Store).RunNextCrossProjectNodeStart(ctx)
				must(t, err)
				if !worked {
					t.Fatal("one cross-project finish wake was lost")
				}
			}
			drainAutomation(t, ctx, f.Store)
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
		_, err := store.PlanningForTest(f.Store).UpdateCrossProjectPlanDependency(ctx, f.owner, middle.ID, receiver.ID, store.UpdateCrossProjectPlanDependencyInput{
			TargetID: "node:" + receiver.ID + ":" + causeProofNode, Revision: planActivityRevisionFixture(t, f.Store, f.owner, middle.ID, receiver.ID, "node:"+receiver.ID+":"+causeProofNode), Kind: "finish_to_start",
			Predecessor: store.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: origin.ID, ActivityID: "record:" + origin.ID},
		})
		must(t, err)
		before := f.nodeState(t, middle, receiver, "prepare", "active")
		_, err = f.ActOnRecordNode(ctx, f.owner, middle.ID, receiver.ID, "prepare", store.RecordNodeActionInput{Revision: requireNodeState(t, before, "prepare", "active").ActionRevision, Attempt: 1, Action: "confirm"})
		must(t, err)
		f.closeProof(t, middle, receiver)
		f.nodeState(t, middle, receiver, causeProofNode, "waiting")
		f.complete(t, source, origin, true)
		var oldJob int64
		must(t, f.db.QueryRowContext(ctx, `SELECT id FROM cross_project_node_start_jobs WHERE (tenant_id,project_id,record_id)=($1,$2,$3)
			ORDER BY ready_at,id LIMIT 1`, f.owner.TenantID, middle.ID, receiver.ID).Scan(&oldJob))
		origin, err = readWorkItemRecord(f.Store, ctx, f.owner, source.ID, origin.ID)
		must(t, err)
		active := "active"
		reopened, err := updateRecordForTest(f.Store, ctx, f.owner, source.ID, origin.ID, store.UpdateRecordInput{Revision: origin.Revision, Status: &active})
		must(t, err)
		f.complete(t, source, reopened, false)
		f.nodeState(t, middle, receiver, causeProofNode, "waiting")
		worked, err := store.PlanningForTest(f.Store).RunNextCrossProjectNodeStart(ctx)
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
		drainAutomation(t, ctx, f.Store)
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
	createTask := func(title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(f.Store, ctx, f.owner, target.ID, store.CreateRecordInput{
			Title: title, TypeID: causeReviewTask, OwnerID: plan.ID, RoleAssignments: map[string][]string{"lead": {f.owner.MemberID}},
		}, "")
		must(t, err)
		f.activate(t, target, item)
		return item
	}
	first, second := createTask("等待外部部署的前置任务"), createTask("等待本地前置任务的验收任务")
	f.nodeState(t, target, first, causeProofNode, "active")
	_, err := store.PlanningForTest(f.Store).UpdateCrossProjectPlanDependency(ctx, f.owner, target.ID, first.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + first.ID + ":" + causeProofNode, Revision: planActivityRevisionFixture(t, f.Store, f.owner, target.ID, first.ID, "node:"+first.ID+":"+causeProofNode), Kind: "finish_to_finish",
		Predecessor: store.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	})
	must(t, err)
	f.nodeState(t, target, second, causeProofNode, "active")
	_, err = store.PlanningForTest(f.Store).UpdateRecordPlanTaskDependencies(ctx, f.owner, target.ID, plan.ID, second.ID, store.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, f.Store, f.owner, target.ID, plan.ID, "record:"+second.ID), Set: []store.TaskDependency{{PredecessorID: first.ID, Kind: "finish_to_finish"}},
	})
	must(t, err)
	f.closeProof(t, target, second)
	f.closeProof(t, target, first)
	f.nodeState(t, target, first, causeProofNode, "active")
	f.nodeState(t, target, second, causeProofNode, "active")
	upstreamRun := f.complete(t, source, upstream, true)
	worked, err := store.PlanningForTest(f.Store).RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if !worked {
		t.Fatal("upstream automation did not enqueue a cross-project finish wake")
	}
	drainAutomation(t, ctx, f.Store)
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
		local, err := createRecordForTest(f.Store, ctx, f.owner, target.ID, store.CreateRecordInput{
			Title: "等待人工远程前置的本地任务", TypeID: causeReviewTask, OwnerID: receiver.ID, RoleAssignments: map[string][]string{"lead": {f.owner.MemberID}},
		}, "")
		must(t, err)
		f.activate(t, target, local)
		f.nodeState(t, target, local, causeProofNode, "active")
		_, err = store.PlanningForTest(f.Store).UpdateCrossProjectPlanDependency(ctx, f.owner, target.ID, local.ID, store.UpdateCrossProjectPlanDependencyInput{
			TargetID: "node:" + local.ID + ":" + causeProofNode, Revision: planActivityRevisionFixture(t, f.Store, f.owner, target.ID, local.ID, "node:"+local.ID+":"+causeProofNode), Kind: "finish_to_finish",
			Predecessor: store.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: manual.ID, ActivityID: "record:" + manual.ID},
		})
		must(t, err)
		targetNode := "node:" + receiver.ID + ":" + causeProofNode
		f.nodeState(t, target, receiver, "prepare", "active")
		dependency, err := store.PlanningForTest(f.Store).UpdateRecordPlanActivityDependencies(ctx, f.owner, target.ID, receiver.ID, store.UpdateRecordPlanActivityDependenciesInput{
			TargetID: targetNode, Revision: planActivityRevisionFixture(t, f.Store, f.owner, target.ID, receiver.ID, targetNode), Set: []store.PlanActivityDependency{{PredecessorID: "record:" + local.ID, Kind: "finish_to_start"}},
		})
		must(t, err)
		_, err = store.PlanningForTest(f.Store).UpdateCrossProjectPlanDependency(ctx, f.owner, target.ID, receiver.ID, store.UpdateCrossProjectPlanDependencyInput{
			TargetID: targetNode, Revision: dependency.ActivityRevision, Kind: "finish_to_start",
			Predecessor: store.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: automated.ID, ActivityID: "record:" + automated.ID},
		})
		must(t, err)
		_, err = f.ActOnRecordNode(ctx, f.owner, target.ID, receiver.ID, "prepare", store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, f, f.owner, target.ID, receiver.ID, "prepare"), Attempt: 1, Action: "confirm"})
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
			worked, err := store.PlanningForTest(f.Store).RunNextCrossProjectNodeStart(ctx)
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
		drainAutomation(t, ctx, f.Store)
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
	crossSpace := store.CrossSpaceServiceForTest(f.Store)
	ctx := t.Context()
	sourceSpace, sourceRevision := f.release(t, "源空间因果")
	targetSpace, targetRevision := f.release(t, "目标空间因果")
	source := f.project(t, sourceSpace, sourceRevision, "上游部署")
	target := f.project(t, targetSpace, targetRevision, "跨空间验收")
	f.rules(t, source, causeReviewKind, target)
	const direction = store.CrossSpaceSyncSourceToTarget
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(f.owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "部署依赖", ReverseName: "外部部署",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: causeTaskKind, WorkflowIDs: []string{causeTaskFlow}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: causeReviewKind, WorkflowIDs: []string{causeReviewFlow}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(f.owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(f.owner), source.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{causeTaskFlow}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(f.owner), target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []store.CrossSpaceFlowRule{{Name: "确认部署后允许验收", Mode: store.CrossSpaceFlowPrerequisite,
			Source: store.CrossSpaceFlowSource{WorkflowID: causeTaskFlow, Kind: store.CrossSpaceFlowStatusTransition, FromStatusID: "active", ToStatusID: "done"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: causeReviewFlow, NodeID: causeProofNode}}},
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
			_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(f.owner), source.ID, origin.ID, store.CreateCrossSpaceRecordLinkInput{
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
			worked, err := store.CrossSpaceServiceForTest(f.Store).RunNextCrossSpaceSync(ctx)
			must(t, err)
			if !worked {
				t.Fatal("target-arrival wake was not consumed")
			}
			f.nodeState(t, target, receiver, causeProofNode, "completed")
			for range 3 {
				worked, err := store.CrossSpaceServiceForTest(f.Store).RunNextCrossSpaceSync(ctx)
				must(t, err)
				if !worked {
					break
				}
			}
			drainAutomation(t, ctx, f.Store)
			var originProject string
			if tc.automated {
				originProject = source.ID
			}
			f.assertCompletion(t, target, receiver, originProject, originRun)
		})
	}
}
