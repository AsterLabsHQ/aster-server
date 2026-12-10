package crossspace_test

import (
	"encoding/json"
	"testing"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestCrossSpaceFlowSystemSourceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const direction = crossspacekit.CrossSpaceSyncSourceToTarget
	const graph, automatic, review = "review-flow", "auto-check", "review"
	config := projectfixture.SampleDefinition()
	config.Revision = 1
	config.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{{ID: "private-origin", Name: "来源隐私",
		Match: "all", Participants: true, Conditions: []configmodel.WorkItemVisibilityCondition{
			{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)},
		}}}
	config.Workflows[0].Transitions = append(config.Workflows[0].Transitions, configmodel.ProjectWorkflowTransition{From: "closed", To: "open"})
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, graph)
	config.Workflows = append(config.Workflows, configmodel.ProjectWorkflow{ID: graph, Key: graph, Name: "复核流程", InitialStatusID: "open",
		Statuses: []configmodel.WorkflowStatus{{ID: "open", Name: "待开始", Category: "todo"},
			{ID: "running", Name: "处理中", Category: "in_progress"}, {ID: "closed", Name: "已结束", Category: "done"}},
		NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: automatic, InProgressStatusID: "running", CompletedStatusID: "closed",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: automatic, Name: "自动检查", Completion: "automatic"},
				{ID: review, Name: "人工复核", Completion: "any", RoleIDs: []string{"qa"}}},
			Edges: []configmodel.ProjectNodeEdge{{From: automatic, To: review}}}})
	project := func(name string) definitionkit.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name)
		must(t, err)
		result, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, config)
		must(t, err)
		return result
	}
	initial, intermediate, verification, final := project("人工来源"), project("状态接收"), project("自动检查"), project("后续复核")
	configure := func(source, target definitionkit.Project, sourceFlow string, targetFlows []string, rules ...crossspacekit.CrossSpaceFlowRule) crossspacekit.CrossSpaceRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacekit.CreateCrossSpaceRelationInput{
			Name: "审批流转", ReverseName: "审批来源",
			Source: crossspacekit.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{sourceFlow}},
			Target: crossspacekit.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: targetFlows},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction,
			crossspacekit.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{sourceFlow}})
		must(t, err)
		_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacekit.CrossSpaceFlowRulesInput{
			Enabled: true, ExpectedGrantRevision: grant.Grant.Revision, Rules: rules,
		})
		must(t, err)
		return relation
	}
	statusSource := crossspacekit.CrossSpaceFlowSource{WorkflowID: "regular", Kind: crossspacekit.CrossSpaceFlowStatusTransition, FromStatusID: "open", ToStatusID: "closed"}
	statusTarget := crossspacekit.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"}
	nodeTarget := crossspacekit.CrossSpaceFlowTarget{WorkflowID: graph, NodeID: automatic}
	first := configure(initial, intermediate, "regular", []string{"regular"},
		crossspacekit.CrossSpaceFlowRule{Name: "状态联动", Source: statusSource, Target: statusTarget})
	second := configure(intermediate, verification, "regular", []string{graph},
		crossspacekit.CrossSpaceFlowRule{Name: "状态前置", Mode: crossspacekit.CrossSpaceFlowPrerequisite, Source: statusSource, Target: nodeTarget})
	third := configure(verification, final, graph, []string{graph, "regular"},
		crossspacekit.CrossSpaceFlowRule{Name: "节点完成前置", Mode: crossspacekit.CrossSpaceFlowPrerequisite, Target: nodeTarget,
			Source: crossspacekit.CrossSpaceFlowSource{WorkflowID: graph, Kind: crossspacekit.CrossSpaceFlowNodeCompleted, NodeID: automatic}},
		crossspacekit.CrossSpaceFlowRule{Name: "人工到达联动", Target: statusTarget,
			Source: crossspacekit.CrossSpaceFlowSource{WorkflowID: graph, Kind: crossspacekit.CrossSpaceFlowNodeActivated, NodeID: review}})
	create := func(project definitionkit.Project, workflowID, title string) workitemkit.Record {
		t.Helper()
		item, err := world.WorkItems.CreateRecord(ctx, workItemActor(owner), project.ID, workitemkit.CreateWorkItemInput{TypeID: "bug", WorkflowID: workflowID, Title: title}, "")
		must(t, err)
		return item
	}
	link := func(relation crossspacekit.CrossSpaceRelation, source definitionkit.Project, item workitemkit.Record, target definitionkit.Project, receiver workitemkit.Record) {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, item.ID, crossspacekit.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: receiver.ID,
		})
		must(t, err)
	}
	read := func(project definitionkit.Project, item workitemkit.Record) workitemkit.Record {
		t.Helper()
		result, err := world.WorkItems.Record(ctx, workItemActor(owner), project.ID, item.ID)
		must(t, err)
		return result
	}
	status := func(project definitionkit.Project, item workitemkit.Record, next string) {
		t.Helper()
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), project.ID, item.ID, workitemkit.UpdateRecordTxInput{Revision: read(project, item).Revision, Status: &next})
		must(t, err)
	}
	node := func(project definitionkit.Project, item workitemkit.Record, expected string) {
		t.Helper()
		flow, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActor(owner), project.ID, item.ID)
		must(t, err)
		requireNodeState(t, flow, automatic, expected)
	}
	consume := func(expected bool) {
		t.Helper()
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
		must(t, err)
		if worked != expected {
			t.Fatalf("cross-space worker processed a job=%t, expected %t", worked, expected)
		}
	}
	assertSystemWake := func(item workitemkit.Record, event, expectedStatus, expectedCode string) {
		t.Helper()
		var n int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_sync_jobs job
			JOIN audit_events a ON (a.tenant_id,a.project_id,a.id)=(job.tenant_id,job.source_project_id,job.source_event_id)
			WHERE (job.tenant_id,job.target_record_id,job.status,job.code,a.event_type)=($1,$2,$3,$4,$5)
			AND job.target_node_id=$6 AND job.target_node_attempt=1
			AND a.actor_cross_space_sync_job_id IS NOT NULL`, owner.TenantID, item.ID, expectedStatus, expectedCode, event, automatic).Scan(&n))
		if n != 1 {
			t.Fatalf("expected one %s job from system %s, got %d", expectedStatus, event, n)
		}
	}

	a := create(initial, "regular", "人工触发")
	b := create(intermediate, "regular", "系统进入状态")
	c := create(verification, graph, "状态检查")
	d := create(final, graph, "节点检查")
	direct := create(final, "regular", "直接联动不重放")
	link(first, initial, a, intermediate, b)
	link(second, intermediate, b, verification, c)
	link(third, verification, c, final, d)
	link(third, verification, c, final, direct)
	consume(true) // The first association check is unmet before the source progresses.
	consume(true)
	consume(false)
	node(verification, c, "active")
	node(final, d, "active")
	status(initial, a, "closed")
	consume(true)
	if got := read(intermediate, b).Status; got != "closed" {
		t.Fatalf("first transition did not apply: %s", got)
	}
	assertSystemWake(c, "work_item.status_changed", "pending", "")
	consume(true)
	node(verification, c, "completed")
	assertSystemWake(d, "work_item.node_completed", "pending", "")
	consume(true)
	node(final, d, "completed")
	consume(false)
	if got := read(final, direct).Status; got != "open" {
		t.Fatalf("internal successor activation was replayed as an event-driven direct rule: %s", got)
	}

	a = create(initial, "regular", "再次触发")
	b = create(intermediate, "regular", "系统来源重新打开")
	c = create(verification, graph, "旧证据无效")
	link(first, initial, a, intermediate, b)
	link(second, intermediate, b, verification, c)
	consume(true)
	consume(false)
	status(initial, a, "closed")
	consume(true)
	assertSystemWake(c, "work_item.status_changed", "pending", "")
	status(intermediate, b, "open")
	consume(true)
	assertSystemWake(c, "work_item.status_changed", "skipped", "source_process_superseded")
	node(verification, c, "active")
	consume(false)

	status(initial, a, "open")
	status(initial, a, "closed")
	consume(true)
	assertSystemWake(c, "work_item.status_changed", "pending", "")
	_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), intermediate.ID, b.ID, workitemkit.UpdateRecordTxInput{
		Revision: read(intermediate, b).Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private"`)},
	})
	must(t, err)
	consume(true)
	assertSystemWake(c, "work_item.status_changed", "skipped", "endpoint_unavailable")
	node(verification, c, "active")
	consume(false)
}
