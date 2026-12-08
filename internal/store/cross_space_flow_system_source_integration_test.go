package store_test

import (
	"encoding/json"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceFlowSystemSourceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	const direction = store.CrossSpaceSyncSourceToTarget
	const graph, automatic, review = "review-flow", "auto-check", "review"
	config := sampleProjectDefinition()
	config.Revision = 1
	config.Types[0].VisibilityRules = []store.WorkItemVisibilityRule{{ID: "private-origin", Name: "来源隐私",
		Match: "all", Participants: true, Conditions: []store.WorkItemVisibilityCondition{
			{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)},
		}}}
	config.Workflows[0].Transitions = append(config.Workflows[0].Transitions, store.ProjectWorkflowTransition{From: "closed", To: "open"})
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, graph)
	config.Workflows = append(config.Workflows, store.ProjectWorkflow{ID: graph, Key: graph, Name: "复核流程", InitialStatusID: "open",
		Statuses: []store.WorkflowStatus{{ID: "open", Name: "待开始", Category: "todo"},
			{ID: "running", Name: "处理中", Category: "in_progress"}, {ID: "closed", Name: "已结束", Category: "done"}},
		NodeFlow: &store.ProjectNodeFlow{StartNodeID: automatic, InProgressStatusID: "running", CompletedStatusID: "closed",
			Nodes: []store.ProjectWorkflowNode{{ID: automatic, Name: "自动检查", Completion: "automatic"},
				{ID: review, Name: "人工复核", Completion: "any", RoleIDs: []string{"qa"}}},
			Edges: []store.ProjectNodeEdge{{From: automatic, To: review}}}})
	project := func(name string) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name)
		must(t, err)
		release := publishDefinitionFixture(t, repo, owner, space.ID, config)
		result, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return result
	}
	initial, intermediate, verification, final := project("人工来源"), project("状态接收"), project("自动检查"), project("后续复核")
	configure := func(source, target store.Project, sourceFlow string, targetFlows []string, rules ...store.CrossSpaceFlowRule) store.CrossSpaceRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
			Name: "审批流转", ReverseName: "审批来源",
			Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{sourceFlow}},
			Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: targetFlows},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction,
			store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{sourceFlow}})
		must(t, err)
		_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
			Enabled: true, ExpectedGrantRevision: grant.Grant.Revision, Rules: rules,
		})
		must(t, err)
		return relation
	}
	statusSource := store.CrossSpaceFlowSource{WorkflowID: "regular", Kind: store.CrossSpaceFlowStatusTransition, FromStatusID: "open", ToStatusID: "closed"}
	statusTarget := store.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"}
	nodeTarget := store.CrossSpaceFlowTarget{WorkflowID: graph, NodeID: automatic}
	first := configure(initial, intermediate, "regular", []string{"regular"},
		store.CrossSpaceFlowRule{Name: "状态联动", Source: statusSource, Target: statusTarget})
	second := configure(intermediate, verification, "regular", []string{graph},
		store.CrossSpaceFlowRule{Name: "状态前置", Mode: store.CrossSpaceFlowPrerequisite, Source: statusSource, Target: nodeTarget})
	third := configure(verification, final, graph, []string{graph, "regular"},
		store.CrossSpaceFlowRule{Name: "节点完成前置", Mode: store.CrossSpaceFlowPrerequisite, Target: nodeTarget,
			Source: store.CrossSpaceFlowSource{WorkflowID: graph, Kind: store.CrossSpaceFlowNodeCompleted, NodeID: automatic}},
		store.CrossSpaceFlowRule{Name: "人工到达联动", Target: statusTarget,
			Source: store.CrossSpaceFlowSource{WorkflowID: graph, Kind: store.CrossSpaceFlowNodeActivated, NodeID: review}})
	create := func(project store.Project, workflowID, title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", WorkflowID: workflowID, Title: title}, "")
		must(t, err)
		return item
	}
	link := func(relation store.CrossSpaceRelation, source store.Project, item store.Record, target store.Project, receiver store.Record) {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), source.ID, item.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: receiver.ID,
		})
		must(t, err)
	}
	read := func(project store.Project, item store.Record) store.Record {
		t.Helper()
		result, err := readWorkItemRecord(repo, ctx, owner, project.ID, item.ID)
		must(t, err)
		return result
	}
	status := func(project store.Project, item store.Record, next string) {
		t.Helper()
		_, err := updateRecordForTest(repo, ctx, owner, project.ID, item.ID, store.UpdateRecordInput{Revision: read(project, item).Revision, Status: &next})
		must(t, err)
	}
	node := func(project store.Project, item store.Record, expected string) {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, item.ID)
		must(t, err)
		requireNodeState(t, flow, automatic, expected)
	}
	consume := func(expected bool) {
		t.Helper()
		worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
		must(t, err)
		if worked != expected {
			t.Fatalf("cross-space worker processed a job=%t, expected %t", worked, expected)
		}
	}
	assertSystemWake := func(item store.Record, event, expectedStatus, expectedCode string) {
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
	_, err := updateRecordForTest(repo, ctx, owner, intermediate.ID, b.ID, store.UpdateRecordInput{
		Revision: read(intermediate, b).Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private"`)},
	})
	must(t, err)
	consume(true)
	assertSystemWake(c, "work_item.status_changed", "skipped", "endpoint_unavailable")
	node(verification, c, "active")
	consume(false)
}
