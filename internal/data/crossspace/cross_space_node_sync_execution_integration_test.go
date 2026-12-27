package crossspace_test

import (
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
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

func TestCrossSpaceNodeSyncExecutionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const forward, reverse = crossspacemodel.CrossSpaceSyncSourceToTarget, crossspacemodel.CrossSpaceSyncTargetToSource
	const alice, bob, sourceOnly = "chen", "zhou", "fang"

	newProject := func(name string, config configmodel.ProjectDefinition) (definitionmodel.Project, int64) {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name+"空间")
		must(t, err)
		project, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, config)
		must(t, err)
		for _, memberID := range []string{alice, bob} {
			_, err := world.Definition.SetProjectMember(ctx, definitionActor(owner), project.ID, memberID, "editor")
			must(t, err)
		}
		published, err := world.Definition.Config(ctx, definitionActor(owner), project.ID)
		must(t, err)
		return project, published.Revision
	}
	sourceConfig, targetConfig := projectfixture.NodeFlowDefinition(), projectfixture.NodeFlowDefinition()
	sourceNodes := sourceConfig.Workflows[0].NodeFlow.Nodes
	sourceNodes[0].AssigneeMode, sourceNodes[0].RoleIDs = configengine.NodeAssigneeModeDirect, nil
	sourceNodes[1].RoleIDs = []string{"developer", "qa"}
	targetNodes := targetConfig.Workflows[0].NodeFlow.Nodes
	targetNodes[0].RoleIDs = []string{"lead", "qa"}
	targetNodes[1].AssigneeMode, targetNodes[1].RoleIDs = configengine.NodeAssigneeModeDirect, nil
	source, sourceRelease := newProject("节点职能发送", sourceConfig)
	target, targetRelease := newProject("节点职能接收", targetConfig)
	_, err := world.Definition.SetProjectMember(ctx, definitionActor(owner), source.ID, sourceOnly, "editor")
	must(t, err)

	node := func(id string) crossspacemodel.CrossSpaceNodeSyncNodeRef {
		return crossspacemodel.CrossSpaceNodeSyncNodeRef{WorkflowID: "delivery-flow", NodeID: id}
	}
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "节点资源同步", ReverseName: "节点资源来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grantInput := crossspacemodel.CrossSpaceNodeSyncGrantInput{
		ExpectedDefinitionRevision: sourceRelease, Enabled: true, Nodes: []crossspacemodel.CrossSpaceNodeSyncGrantNode{
			{CrossSpaceNodeSyncNodeRef: node("intake")}, {CrossSpaceNodeSyncNodeRef: node("build"), IncludeSchedule: true},
		},
	}
	grant, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, forward, grantInput)
	must(t, err)
	ruleInput := crossspacemodel.CrossSpaceNodeSyncRulesInput{
		ExpectedGrantRevision: grant.Grant.Revision, ExpectedDefinitionRevision: targetRelease, Enabled: true,
		Rules: []crossspacemodel.CrossSpaceNodeSyncRule{
			{Name: "接收负责人", Source: node("intake"), Target: node("intake"), TargetRoleID: "qa", Mode: crossspacemodel.CrossSpaceNodeSyncAssignees},
			{Name: "实施资源", Source: node("build"), Target: node("build"), Mode: crossspacemodel.CrossSpaceNodeSyncAssigneesAndSchedule},
		},
	}
	rules, err := crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, forward, ruleInput)
	must(t, err)
	if !rules.Effective {
		t.Fatalf("fixture receiver rules are not authorized: %+v", rules)
	}
	reverseGrant, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, reverse,
		crossspacemodel.CrossSpaceNodeSyncGrantInput{Enabled: true, ExpectedDefinitionRevision: targetRelease,
			Nodes: []crossspacemodel.CrossSpaceNodeSyncGrantNode{{CrossSpaceNodeSyncNodeRef: node("intake")}}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, reverse, crossspacemodel.CrossSpaceNodeSyncRulesInput{
		ExpectedGrantRevision: reverseGrant.Grant.Revision, ExpectedDefinitionRevision: sourceRelease, Enabled: true,
		Rules: []crossspacemodel.CrossSpaceNodeSyncRule{{Name: "校验反向不回声", Source: node("intake"), Target: node("intake"), Mode: crossspacemodel.CrossSpaceNodeSyncAssignees}},
	})
	must(t, err)
	from, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "来源"}, "")
	must(t, err)
	to, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "接收",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}}}, "")
	must(t, err)
	edge, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
	})
	must(t, err)

	record := func(projectID, id string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.Record(ctx, workItemActor(owner), projectID, id)
		must(t, err)
		return item
	}
	setOwners := func(projectID, id, nodeID string, members ...string) {
		t.Helper()
		_, err := world.WorkItems.SetRecordNodeAssignees(ctx, workItemActor(owner), projectID, id, nodeID,
			workitemmodel.SetRecordNodeAssigneesInput{Revision: nodeAssigneeRevision(t, world, owner, projectID, id, nodeID), MemberIDs: append([]string{}, members...)})
		must(t, err)
	}
	setSourceRole := func(memberID string) {
		t.Helper()
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, from.ID, workitemtx.UpdateRecordTxInput{
			Revision: record(source.ID, from.ID).Revision, RoleAssignments: map[string][]string{"developer": {memberID}},
		})
		must(t, err)
	}
	type planSnapshot struct {
		workItemRevision planningmodel.WorkItemRevision
		Settings         planningmodel.RecordPlanSettingsView
	}
	plan := func(projectID, id string) planSnapshot {
		t.Helper()
		value, err := world.Planning.RecordPlan(ctx, planningmodel.Actor{Subject: actorSubject(owner)}, projectID, id)
		must(t, err)
		return planSnapshot{workItemRevision: value.WorkItemRevision, Settings: value.Settings}
	}
	savePlan := func(projectID, id string, schedules []planningmodel.RecordPlanNodeSchedule, milestones []planningmodel.RecordPlanMilestone) {
		t.Helper()
		current := plan(projectID, id)
		current.Settings.NodeSchedules, current.Settings.Milestones = schedules, milestones
		_, err := world.Planning.UpdateRecordPlan(ctx, planningmodel.Actor{Subject: actorSubject(owner)}, projectID, id, planningmodel.UpdateRecordPlanInput{
			RecordRevision: current.workItemRevision, SettingsRevision: *current.Settings.FullRevision, RecordPlanSettings: current.Settings.RecordPlanSettings,
		})
		must(t, err)
	}
	schedule := func(nodeID, start, due string) planningmodel.RecordPlanNodeSchedule {
		return planningmodel.RecordPlanNodeSchedule{NodeID: nodeID, Schedule: planningmodel.Schedule{StartDate: start, DueDate: due}}
	}
	assertPlan := func(projectID, id string, want ...planningmodel.RecordPlanNodeSchedule) {
		t.Helper()
		current := plan(projectID, id)
		got := current.Settings.NodeSchedules
		if !slices.Equal(got, want) {
			t.Fatalf("expected node schedules %+v, got %+v", want, got)
		}
	}
	assertOwners := func(projectID, id, nodeID string, want ...string) {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActor(owner), projectID, id)
		must(t, err)
		i := slices.IndexFunc(flow.Nodes, func(node configmodel.RecordNode) bool { return node.NodeID == nodeID })
		if i == -1 || !slices.Equal(flow.Nodes[i].AssigneeIDs, want) {
			t.Fatalf("expected %s assignees %v, got nodes %+v", nodeID, want, flow.Nodes)
		}
	}
	runs := func(spaceID, direction string) []crossspacemodel.CrossSpaceSyncRun {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceSyncRuns(ctx, crossSpaceActor(owner), spaceID, relation.ID, direction, crossspacemodel.ReceiptPageQuery{})
		must(t, err)
		return page.Items
	}
	assertNoWork := func() {
		t.Helper()
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
		must(t, err)
		if worked {
			t.Fatalf("unexpected cross-space job: forward=%+v reverse=%+v", runs(target.SpaceID, forward), runs(source.SpaceID, reverse))
		}
	}
	consume := func(status string) crossspacemodel.CrossSpaceSyncRun {
		t.Helper()
		before := runs(target.SpaceID, forward)
		if len(before) == 0 || before[0].Status != "pending" {
			t.Fatalf("no pending node synchronization before worker: %+v", before)
		}
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
		must(t, err)
		after := runs(target.SpaceID, forward)
		if !worked || len(after) != len(before) || after[0].ID != before[0].ID ||
			after[0].Status != status || after[0].Kind != "node_sync" || after[0].Attempts != before[0].Attempts+1 || after[0].FinishedAt == nil {
			t.Fatalf("invalid node synchronization receipt: ran=%v before=%+v after=%+v", worked, before, after)
		}
		assertNoWork()
		return after[0]
	}
	assertAudit := func(run crossspacemodel.CrossSpaceSyncRun, eventType, nodeID string) {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
			WHERE (a.tenant_id,a.project_id,a.resource_id,a.actor_cross_space_sync_job_id,a.event_type)=($1,$2,$3,$4,$5)
			AND a.actor_member_id IS NULL AND a.actor_application_id IS NULL
			AND o.payload->'actor'->>'kind'='system' AND o.payload->'actor'->>'crossSpaceSyncJobId'=$4
			AND ($6='' OR a.details->>'nodeId'=$6)
			AND CASE WHEN a.event_type='work_item.plan_updated' THEN NOT o.customer_visible AND o.customer_payload IS NULL
				ELSE o.customer_visible AND jsonb_typeof(o.customer_payload)='object' END
			AND NOT (coalesce(o.customer_payload,'{}'::jsonb) ? 'actor')
			AND NOT (coalesce(o.customer_payload->'data','{}'::jsonb) ?| ARRAY['memberIds','previousMemberIds','sourceRecordId','targetRoleId'])`,
			owner.TenantID, target.ID, to.ID, run.ID, eventType, nodeID).Scan(&count))
		if count != 1 {
			t.Fatalf("expected one scoped and redacted %s audit for job %s, got %d", eventType, run.ID, count)
		}
	}

	tiny := schedule("intake", "2026-11-30", "2026-11-30")
	savePlan(source.ID, from.ID, []planningmodel.RecordPlanNodeSchedule{tiny}, nil)
	assertNoWork()
	savePlan(source.ID, from.ID, []planningmodel.RecordPlanNodeSchedule{tiny}, []planningmodel.RecordPlanMilestone{{ID: "marker", Title: "仅进度标记", Date: "2026-12-01"}})
	assertNoWork()

	setOwners(source.ID, from.ID, "intake", alice)
	publishCrossSpaceTestModule(t, world, owner, source, "delivery")
	publishCrossSpaceTestModule(t, world, owner, target, "delivery")
	ownersRun := consume("succeeded")
	applied := record(target.ID, to.ID)
	if !slices.Equal(applied.RoleAssignments["qa"], []string{alice}) ||
		!slices.Equal(applied.RoleAssignments["lead"], []string{owner.MemberID}) || applied.Revision != to.Revision+1 {
		t.Fatalf("owner-only rule did not update only the selected role: %+v", applied)
	}
	assertOwners(source.ID, from.ID, "intake", alice)
	assertPlan(target.ID, to.ID)
	assertAudit(ownersRun, "work_item.roles_changed", "")
	if len(runs(source.SpaceID, reverse)) != 0 {
		t.Fatal("system assignment caused a reciprocal job")
	}
	t.Run("a published definition invalidates pending node synchronization", func(t *testing.T) {
		setOwners(source.ID, from.ID, "intake", bob)
		definition := readProjectDefinition(t, world, owner, target.ID)
		definition.Workflows[0].NodeFlow.Nodes[0].Name = "新版接收节点"
		published, err := publishProjectDefinition(ctx, world.Definition, owner, target.ID, definition)
		must(t, err)
		ruleInput.ExpectedDefinitionRevision = published.Revision
		if run := consume("skipped"); run.Code != "definition_changed" {
			t.Fatalf("expected the queued job's definition to be stale: %+v", run)
		}
		if got := record(target.ID, to.ID).RoleAssignments["qa"]; !slices.Equal(got, []string{alice}) {
			t.Fatalf("the skipped job changed the target role: %v", got)
		}
	})
	setOwners(source.ID, from.ID, "intake")
	consume("succeeded")
	if role := record(target.ID, to.ID).RoleAssignments["qa"]; len(role) != 0 {
		t.Fatalf("clearing source owners did not clear the receiver role: %v", role)
	}

	setSourceRole(alice)
	roleRun := consume("succeeded")
	assertOwners(target.ID, to.ID, "build", alice)
	assertAudit(roleRun, "work_item.node_assignees_changed", "build")
	initialSchedule := schedule("build", "2026-12-02", "2026-12-04")
	savePlan(source.ID, from.ID, []planningmodel.RecordPlanNodeSchedule{initialSchedule, tiny}, nil)
	scheduleRun := consume("succeeded")
	assertPlan(target.ID, to.ID, initialSchedule)
	assertAudit(scheduleRun, "work_item.plan_updated", "")

	t.Run("a role edit that preserves the source roster does not synchronize", func(t *testing.T) {
		setOwners(target.ID, to.ID, "build", bob)
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, from.ID, workitemtx.UpdateRecordTxInput{
			Revision: record(source.ID, from.ID).Revision, RoleAssignments: map[string][]string{
				"developer": {alice}, "qa": {alice},
			},
		})
		must(t, err)
		assertOwners(source.ID, from.ID, "build", alice)
		assertNoWork()
		assertOwners(target.ID, to.ID, "build", bob)
		setOwners(target.ID, to.ID, "build", alice)
		setSourceRole(alice)
		assertNoWork()
	})

	t.Run("a later equivalent role edit does not supersede a queued source roster", func(t *testing.T) {
		setSourceRole(bob)
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, from.ID, workitemtx.UpdateRecordTxInput{
			Revision: record(source.ID, from.ID).Revision, RoleAssignments: map[string][]string{
				"developer": {bob}, "qa": {bob},
			},
		})
		must(t, err)
		consume("succeeded")
		assertOwners(target.ID, to.ID, "build", bob)
		assertNoWork()
		setSourceRole(alice)
		consume("succeeded")
	})

	t.Run("combined schedule changes recheck eligibility of the same stored owner", func(t *testing.T) {
		_, err := world.Definition.SetProjectMember(ctx, definitionActor(owner), target.ID, alice, "viewer")
		must(t, err)
		assertOwners(target.ID, to.ID, "build")
		savePlan(source.ID, from.ID, []planningmodel.RecordPlanNodeSchedule{schedule("build", "2026-12-03", "2026-12-04"), tiny}, nil)
		if run := consume("skipped"); run.Code != "target_assignees_unavailable" {
			t.Fatalf("expected a roster eligibility guard before schedule write: %+v", run)
		}
		assertPlan(target.ID, to.ID, initialSchedule)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(owner), target.ID, alice, "editor")
		must(t, err)
		assertOwners(target.ID, to.ID, "build", alice)
		savePlan(source.ID, from.ID, []planningmodel.RecordPlanNodeSchedule{initialSchedule, tiny}, nil)
		if run := consume("skipped"); run.Code != "unchanged" {
			t.Fatalf("equal current data should need no write: %+v", run)
		}
	})

	t.Run("unrelated target plan changes can survive a queued update", func(t *testing.T) {
		setSourceRole(bob)
		otherSchedule := schedule("quick", "2026-12-07", "2026-12-08")
		milestone := planningmodel.RecordPlanMilestone{ID: "manual", Title: "本地里程碑", Date: "2026-12-08"}
		savePlan(target.ID, to.ID, []planningmodel.RecordPlanNodeSchedule{initialSchedule, otherSchedule}, []planningmodel.RecordPlanMilestone{milestone})
		consume("succeeded")
		assertOwners(target.ID, to.ID, "build", bob)
		assertPlan(target.ID, to.ID, initialSchedule, otherSchedule)
		if milestones := plan(target.ID, to.ID).Settings.Milestones; !slices.Equal(milestones, []planningmodel.RecordPlanMilestone{milestone}) {
			t.Fatalf("unrelated target milestone was overwritten: %v", milestones)
		}
		setSourceRole(alice)
		consume("succeeded")
	})

	t.Run("manual target schedule protects both dimensions", func(t *testing.T) {
		setSourceRole(bob)
		manual := schedule("build", "2026-12-10", "2026-12-11")
		savePlan(target.ID, to.ID, []planningmodel.RecordPlanNodeSchedule{manual}, nil)
		if run := consume("skipped"); run.Code != "target_node_values_changed" {
			t.Fatalf("unexpected concurrent edit outcome: %+v", run)
		}
		assertOwners(target.ID, to.ID, "build", alice)
		assertPlan(target.ID, to.ID, manual)
	})

	t.Run("changing the target schedule and changing it back still protects it", func(t *testing.T) {
		setSourceRole(alice)
		manual := schedule("build", "2026-12-10", "2026-12-11")
		savePlan(target.ID, to.ID, []planningmodel.RecordPlanNodeSchedule{schedule("build", "2026-12-11", "2026-12-14")}, nil)
		savePlan(target.ID, to.ID, []planningmodel.RecordPlanNodeSchedule{manual}, nil)
		if run := consume("skipped"); run.Code != "target_node_values_changed" {
			t.Fatalf("unexpected target schedule history outcome: %+v", run)
		}
		assertOwners(target.ID, to.ID, "build", alice)
		assertPlan(target.ID, to.ID, manual)
	})

	t.Run("ineligible owner cannot overwrite target schedule", func(t *testing.T) {
		setSourceRole(sourceOnly)
		if run := consume("skipped"); run.Code != "target_assignees_unavailable" {
			t.Fatalf("unexpected membership outcome: %+v", run)
		}
		assertOwners(target.ID, to.ID, "build", alice)
		assertPlan(target.ID, to.ID, schedule("build", "2026-12-10", "2026-12-11"))
	})

	t.Run("combined write rolls back when schedule audit fails", func(t *testing.T) {
		setSourceRole(bob)
		beforeRecord, beforePlan := record(target.ID, to.ID), plan(target.ID, to.ID)
		pending := runs(target.SpaceID, forward)[0]
		_, err := db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT deny_node_sync_schedule_test
			CHECK (actor_cross_space_sync_job_id IS NULL OR event_type <> 'work_item.plan_updated') NOT VALID`)
		must(t, err)
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
		if !worked || err == nil {
			t.Fatalf("injected schedule audit failure did not reach worker transaction: %v, %v", worked, err)
		}
		failed := runs(target.SpaceID, forward)[0]
		if failed.ID != pending.ID || failed.Status != "pending" || failed.Code != "retryable_error" || failed.Attempts != 1 {
			t.Fatalf("worker did not record a retry after rolling back: %+v", failed)
		}
		assertOwners(target.ID, to.ID, "build", alice)
		assertPlan(target.ID, to.ID, beforePlan.Settings.NodeSchedules...)
		if record(target.ID, to.ID).Revision != beforeRecord.Revision || plan(target.ID, to.ID).Settings.Revision != beforePlan.Settings.Revision {
			t.Fatal("combined update left receiver revision changes after rollback")
		}
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND actor_cross_space_sync_job_id=$2`,
			owner.TenantID, pending.ID).Scan(&count))
		if count != 0 {
			t.Fatalf("combined update left %d partial audits", count)
		}
		_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT deny_node_sync_schedule_test`)
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE cross_space_sync_jobs SET next_attempt_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`,
			owner.TenantID, pending.ID)
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at=clock_timestamp()
			WHERE (queue_kind,tenant_id,job_key)=('cross_space_sync',$1,$2)`, owner.TenantID, pending.ID)
		must(t, err)
		retried := consume("succeeded")
		assertOwners(target.ID, to.ID, "build", bob)
		assertPlan(target.ID, to.ID, initialSchedule)
		assertAudit(retried, "work_item.node_assignees_changed", "build")
		assertAudit(retried, "work_item.plan_updated", "")
	})

	t.Run("revoked grant cannot apply queued changes", func(t *testing.T) {
		setOwners(source.ID, from.ID, "intake", alice)
		revoked, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, forward,
			crossspacemodel.CrossSpaceNodeSyncGrantInput{ExpectedRevision: grant.Grant.Revision, Enabled: false})
		must(t, err)
		consume("skipped")
		if role := record(target.ID, to.ID).RoleAssignments["qa"]; len(role) != 0 {
			t.Fatalf("revoked authorization applied to receiver: %v", role)
		}
		grantInput.ExpectedRevision = revoked.Grant.Revision
		renewed, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, forward, grantInput)
		must(t, err)
		ruleInput.ExpectedRevision, ruleInput.ExpectedGrantRevision = rules.Rule.Revision, renewed.Grant.Revision
		ruleInput.Rules = rules.Rule.Rules
		_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, forward, ruleInput)
		must(t, err)
	})

	t.Run("one source event reaches two linked work items", func(t *testing.T) {
		other, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "第二接收项"}, "")
		must(t, err)
		otherEdge, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: other.ID,
		})
		must(t, err)
		setOwners(source.ID, from.ID, "intake", bob)
		for range 2 {
			worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
			must(t, err)
			if !worked {
				t.Fatal("a linked receiver did not get a job")
			}
		}
		assertNoWork()
		for _, id := range []string{to.ID, other.ID} {
			if role := record(target.ID, id).RoleAssignments["qa"]; !slices.Equal(role, []string{bob}) {
				t.Fatalf("receiver %s did not get expected role: %v", id, role)
			}
		}
		must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, otherEdge.ID))
	})

	t.Run("unlink invalidates an already queued job", func(t *testing.T) {
		setOwners(source.ID, from.ID, "intake", alice)
		must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, edge.ID))
		consume("skipped")
		if role := record(target.ID, to.ID).RoleAssignments["qa"]; !slices.Equal(role, []string{bob}) {
			t.Fatalf("a removed relation edge applied to receiver: %v", role)
		}
	})
}
