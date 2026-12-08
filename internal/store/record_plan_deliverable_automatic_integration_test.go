package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestDeliverablesAutomaticallyCompleteNodeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "交付物自动完成")
	must(t, err)

	const proofNode = "collect-evidence"
	const proofOne = "evidence-one"
	const proofTwo = "evidence-two"
	const optionalProof = "optional-evidence"
	const instantProof = "instant-evidence"

	statuses := []store.WorkflowStatus{
		{ID: "pending", Name: "待开始", Category: "todo"},
		{ID: "active", Name: "处理中", Category: "in_progress"},
		{ID: "accepted", Name: "完成", Category: "done"},
	}
	proofStatuses := []store.WorkflowStatus{statuses[0], statuses[2]}
	nodeWorkflow := func(id, name, start string, nodes []store.ProjectWorkflowNode, edges []store.ProjectNodeEdge) store.ProjectWorkflow {
		return store.ProjectWorkflow{ID: id, Key: id, Name: name, InitialStatusID: "pending", Statuses: statuses,
			NodeFlow: &store.ProjectNodeFlow{StartNodeID: start, InProgressStatusID: "active", CompletedStatusID: "accepted", Nodes: nodes, Edges: edges}}
	}
	manual := func(id, name string, returnNodes ...string) store.ProjectWorkflowNode {
		return store.ProjectWorkflowNode{ID: id, Name: name, Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: returnNodes}
	}
	automatic := func(generated ...store.ProjectPlanDeliverableGeneration) store.ProjectWorkflowNode {
		return store.ProjectWorkflowNode{ID: proofNode, Name: "交付物齐备", Completion: "automatic", AutoCompleteOnDeliverables: true,
			PlanDeliverables: &store.ProjectPlanDeliverables{Generate: generated}}
	}
	parallelNodes := []store.ProjectWorkflowNode{manual("prepare", "准备材料")}
	var parallelEdges []store.ProjectNodeEdge
	for _, id := range []string{"proof-a", "proof-b", "proof-c"} {
		node := automatic(store.ProjectPlanDeliverableGeneration{ID: id, TargetTypeID: "artifact", WorkflowID: "instant-artifact-flow", Title: id, RequireCompletion: true})
		node.ID, node.Name = id, id
		parallelNodes = append(parallelNodes, node)
		parallelEdges = append(parallelEdges, store.ProjectNodeEdge{From: "prepare", To: id})
	}
	parallelFlow := nodeWorkflow("parallel-flow", "并行交付", "prepare", parallelNodes, parallelEdges)
	parallelFlow.NodeFlow.ActivityDependencies = []store.ProjectNodeActivityDependency{
		{TargetNodeID: "proof-a", PredecessorNodeID: "proof-b", Kind: "finish_to_finish"},
	}
	configuration := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "review", Key: "review", Name: "评审事项", Visibility: "participants", RoleIDs: []string{"lead"},
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "needs-evidence"}}, WorkflowIDs: []string{"review-flow"}, DefaultWorkflowID: "review-flow"},
			{ID: "instant-review", Key: "instant-review", Name: "即时评审", WorkflowIDs: []string{"instant-review-flow"}, DefaultWorkflowID: "instant-review-flow"},
			{ID: "artifact", Key: "artifact", Name: "交付证据", WorkflowIDs: []string{"artifact-flow", "instant-artifact-flow"}, DefaultWorkflowID: "artifact-flow"},
			{ID: "parallel-task", Key: "parallel-task", Name: "并行交付任务", IsTask: true, RoleIDs: []string{"lead"},
				WorkflowIDs: []string{parallelFlow.ID}, DefaultWorkflowID: parallelFlow.ID,
				PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{
					ID: "task-proof", TargetTypeID: "artifact", Title: "全任务交付证据", RequireCompletion: true,
				}}}},
		},
		Fields: []store.ProjectField{{ID: "needs-evidence", Key: "needs_evidence", Name: "是否走证据复核节点", Kind: "boolean"}},
		Roles:  []store.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Workflows: []store.ProjectWorkflow{
			nodeWorkflow("review-flow", "评审流程", "prepare", []store.ProjectWorkflowNode{
				manual("prepare", "准备材料"),
				automatic(
					store.ProjectPlanDeliverableGeneration{ID: proofOne, TargetTypeID: "artifact", Title: "必需证据一", RequireCompletion: true},
					store.ProjectPlanDeliverableGeneration{ID: proofTwo, TargetTypeID: "artifact", Title: "必需证据二", RequireCompletion: true},
					store.ProjectPlanDeliverableGeneration{ID: optionalProof, TargetTypeID: "artifact", Title: "可选证据"},
				),
				manual("handoff", "交接", proofNode),
			}, []store.ProjectNodeEdge{
				{From: "prepare", To: proofNode, Condition: &store.ProjectNodeCondition{FieldID: "needs-evidence", Equals: json.RawMessage("true")}},
				{From: "prepare", To: "handoff", Otherwise: true},
				{From: proofNode, To: "handoff"},
			}),
			nodeWorkflow("instant-review-flow", "即时评审流程", proofNode, []store.ProjectWorkflowNode{
				automatic(store.ProjectPlanDeliverableGeneration{ID: instantProof, TargetTypeID: "artifact", WorkflowID: "instant-artifact-flow",
					Title: "从已完成状态创建的证据", RequireCompletion: true}),
			}, nil),
			{ID: "artifact-flow", Key: "artifact-flow", Name: "证据状态流", InitialStatusID: "pending", Statuses: proofStatuses,
				Transitions: []store.ProjectWorkflowTransition{{From: "pending", To: "accepted"}, {From: "accepted", To: "pending"}}},
			{ID: "instant-artifact-flow", Key: "instant-artifact-flow", Name: "即时证据状态流", InitialStatusID: "accepted", Statuses: []store.WorkflowStatus{statuses[2]}},
			parallelFlow,
		},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, configuration)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "交付物状态联动项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	create := func(t *testing.T, title string, evidence bool) store.Record {
		t.Helper()
		value, err := json.Marshal(evidence)
		must(t, err)
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "review", Title: title,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}}, Values: map[string]json.RawMessage{"needs-evidence": value}}, "")
		must(t, err)
		return record
	}
	flow := func(t *testing.T, record store.Record) store.RecordNodeFlow {
		t.Helper()
		result, err := repo.RecordNodeFlow(ctx, admin, project.ID, record.ID)
		must(t, err)
		return result
	}
	act := func(t *testing.T, record store.Record, nodeID, action, target string) {
		t.Helper()
		before := flow(t, record)
		node := requireNodeState(t, before, nodeID, "active")
		input := store.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt, Action: action, TargetNodeID: target}
		if action == "return" {
			input.Reason = "按新一轮证据继续复核"
		}
		_, err := repo.ActOnRecordNode(ctx, admin, project.ID, record.ID, nodeID, input)
		must(t, err)
	}
	artifact := func(t *testing.T, source store.Record, binding string) store.Record {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, source.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.NodeID != proofNode {
				continue
			}
			for _, item := range row.GeneratedDeliverables {
				if item.BindingID == binding {
					record, err := readWorkItemRecord(repo, ctx, editor, project.ID, item.RecordID)
					must(t, err)
					return record
				}
			}
		}
		t.Fatalf("generated binding %s did not attach to %s", binding, source.ID)
		return store.Record{}
	}
	transition := func(t *testing.T, record store.Record, status string) store.Record {
		t.Helper()
		updated, err := updateRecordForTest(repo, ctx, editor, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return updated
	}
	assertAutomaticAttempts := func(t *testing.T, record store.Record, attempts ...int) {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT (payload #>> '{data,attempt}')::int, payload::text,
			payload #>> '{actor,kind}', COALESCE(payload #>> '{data,completionTrigger}', ''),
			customer_visible, COALESCE(customer_payload #>> '{data,completionTrigger}', '') FROM event_outbox
			WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.node_completed'
			AND payload #>> '{resource,id}'=$3 AND payload #>> '{data,nodeId}'=$4 ORDER BY position`, admin.TenantID, project.ID, record.ID, proofNode)
		must(t, err)
		defer rows.Close()
		got := []int{}
		publicSource := record.TypeID == "instant-review"
		wantPublicTrigger := ""
		if publicSource {
			wantPublicTrigger = "deliverables"
		}
		for rows.Next() {
			var attempt int
			var payload, actor, trigger, publicTrigger string
			var visible bool
			must(t, rows.Scan(&attempt, &payload, &actor, &trigger, &visible, &publicTrigger))
			if actor != "system" || trigger != "deliverables" || strings.Contains(payload, "artifactId") || strings.Contains(payload, "deliverableId") {
				t.Fatalf("unexpected automatic completion event: %s", payload)
			}
			if visible != publicSource || publicTrigger != wantPublicTrigger {
				t.Fatalf("unexpected projected event visibility %v and trigger %q for %s", visible, publicTrigger, record.TypeID)
			}
			got = append(got, attempt)
		}
		must(t, rows.Err())
		if !slices.Equal(got, attempts) {
			t.Fatalf("automatic completion events for %s = %v, want %v", record.ID, got, attempts)
		}
	}
	assertAutomaticNode := func(t *testing.T, record store.Record, state string, attempt int) store.RecordNodeFlow {
		t.Helper()
		current := flow(t, record)
		node := requireNodeState(t, current, proofNode, state)
		if node.Attempt != attempt || len(node.ConfirmedMemberIDs) != 0 || node.CanSubmit || node.CanSubmitOverride {
			t.Fatalf("automatic node has unexpected attempt, member votes or controls: %+v", node)
		}
		for _, historical := range current.Attempts {
			if historical.NodeID == proofNode && len(historical.Votes) != 0 {
				t.Fatalf("automatic completion persisted a member vote: %+v", historical)
			}
		}
		return current
	}

	t.Run("active node waits for all required evidence", func(t *testing.T) {
		source := create(t, "等待两份必需证据", true)
		first, last := artifact(t, source, proofOne), artifact(t, source, proofTwo)
		_, err := readWorkItemRecord(repo, ctx, editor, project.ID, source.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		act(t, source, "prepare", "confirm", "")
		waiting := assertAutomaticNode(t, source, "active", 1)
		_, err = repo.ActOnRecordNode(ctx, admin, project.ID, source.ID, proofNode, store.RecordNodeActionInput{
			Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "confirm",
		})
		requireDomainError(t, err, http.StatusForbidden, "node_automatic_completion_required")
		first = transition(t, first, "accepted")
		afterFirst := assertAutomaticNode(t, source, "active", 1)
		if afterFirst.Revision != waiting.Revision {
			t.Fatalf("partial evidence changed source revision from %d to %d", waiting.Revision, afterFirst.Revision)
		}
		assertAutomaticAttempts(t, source)
		_, err = db.ExecContext(ctx, `CREATE FUNCTION fail_deliverable_node_event() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.event_type = 'work_item.node_completed' AND NEW.payload #>> '{data,completionTrigger}' = 'deliverables' THEN
				RAISE EXCEPTION 'deliberate deliverable completion event failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER fail_deliverable_node_event BEFORE INSERT ON event_outbox
		FOR EACH ROW EXECUTE FUNCTION fail_deliverable_node_event()`)
		must(t, err)
		t.Cleanup(func() {
			_, err := db.ExecContext(ctx, `DROP TRIGGER IF EXISTS fail_deliverable_node_event ON event_outbox`)
			must(t, err)
		})
		accepted := "accepted"
		_, err = updateRecordForTest(repo, ctx, editor, project.ID, last.ID, store.UpdateRecordInput{Revision: last.Revision, Status: &accepted})
		if err == nil || !strings.Contains(err.Error(), "deliberate deliverable completion event failure") {
			t.Fatalf("expected automatic completion event to fail, got %v", err)
		}
		if persisted := artifact(t, source, proofTwo); persisted.Status != last.Status || persisted.Revision != last.Revision {
			t.Fatalf("failed event committed the triggering deliverable: %+v", persisted)
		}
		if persisted := assertAutomaticNode(t, source, "active", 1); persisted.Revision != waiting.Revision {
			t.Fatalf("failed event committed the source revision: %d", persisted.Revision)
		}
		assertAutomaticAttempts(t, source)
		_, err = db.ExecContext(ctx, `DROP TRIGGER fail_deliverable_node_event ON event_outbox`)
		must(t, err)
		last = transition(t, last, "accepted")
		completed := assertAutomaticNode(t, source, "completed", 1)
		handoff := requireNodeState(t, completed, "handoff", "active")
		var activationRequest, activationActor string
		must(t, db.QueryRowContext(ctx, `SELECT audit.request_id, event.payload #>> '{actor,kind}'
			FROM audit_events audit JOIN event_outbox event ON event.event_id=audit.id
			WHERE (audit.tenant_id,audit.project_id,audit.resource_id,audit.resource_revision)=($1,$2,$3,$4)
			AND audit.event_type='work_item.node_activated' AND audit.details->>'nodeId'='handoff'
			AND (audit.details->>'attempt')::int=$5`,
			admin.TenantID, project.ID, source.ID, completed.Revision, handoff.Attempt).Scan(&activationRequest, &activationActor))
		if activationRequest != "plan-deliverable-auto-complete" || activationActor != "system" {
			t.Fatalf("new attempt lost its automatic completion provenance: %q, %q", activationRequest, activationActor)
		}
		if completed.Status != "active" || artifact(t, source, optionalProof).Status != "pending" {
			t.Fatalf("optional evidence affected the flow: %+v", completed)
		}
		transition(t, last, "accepted")
		assertAutomaticAttempts(t, source, 1)

		first = transition(t, first, "pending")
		act(t, source, "handoff", "return", proofNode)
		assertAutomaticNode(t, source, "active", 2)
		assertAutomaticAttempts(t, source, 1)
		transition(t, first, "accepted")
		second := assertAutomaticNode(t, source, "completed", 2)
		requireNodeState(t, second, "handoff", "active")
		assertAutomaticAttempts(t, source, 1, 2)
		act(t, source, "handoff", "confirm", "")
		if actual := flow(t, source).Status; actual != "accepted" {
			t.Fatalf("ready handoff ended with %q, want accepted", actual)
		}
	})

	t.Run("ready evidence is evaluated only on the chosen branch", func(t *testing.T) {
		ready := create(t, "在节点到达前通过证据", true)
		transition(t, artifact(t, ready, proofOne), "accepted")
		transition(t, artifact(t, ready, proofTwo), "accepted")
		assertAutomaticNode(t, ready, "inactive", 0)
		assertAutomaticAttempts(t, ready)
		act(t, ready, "prepare", "confirm", "")
		requireNodeState(t, assertAutomaticNode(t, ready, "completed", 1), "handoff", "active")
		assertAutomaticAttempts(t, ready, 1)

		skipped := create(t, "跳过交付物节点的可选路径", false)
		transition(t, artifact(t, skipped, proofOne), "accepted")
		transition(t, artifact(t, skipped, proofTwo), "accepted")
		act(t, skipped, "prepare", "confirm", "")
		result := flow(t, skipped)
		requireNodeState(t, result, proofNode, "skipped")
		requireNodeState(t, result, "handoff", "active")
		assertAutomaticAttempts(t, skipped)
	})

	t.Run("initially complete generated evidence can finish the source", func(t *testing.T) {
		source, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "instant-review", Title: "即时交付"}, "instant-review-create")
		must(t, err)
		if actual := assertAutomaticNode(t, source, "completed", 1).Status; actual != "accepted" || artifact(t, source, instantProof).Status != "accepted" {
			t.Fatalf("initially complete item did not finish the source: %s", actual)
		}
		assertAutomaticAttempts(t, source, 1)
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
			AND event_type='work_item.status_changed' AND payload #>> '{resource,id}'=$3
			AND payload #>> '{data,previousStatus}'='pending' AND payload #>> '{data,status}'='accepted'
			AND payload->'actor' = '{"kind":"system"}'::jsonb`, admin.TenantID, project.ID, source.ID).Scan(&count))
		if count != 1 {
			t.Fatalf("unexpected source status-change event count: %d", count)
		}
	})

	t.Run("live and simulated flows rescan parallel candidates after a completion", func(t *testing.T) {
		assignments := map[string][]string{"lead": {admin.MemberID}}
		source, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "parallel-task", Title: "并行交付验收", RoleAssignments: assignments,
		}, "")
		must(t, err)
		act(t, source, "prepare", "confirm", "")
		live := flow(t, source)
		template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
			Name: "并行交付模拟", SpaceID: space.ID, DraftOnly: true,
		})
		must(t, err)
		draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: 1, Name: template.Name, Definition: &configuration,
		})
		must(t, err)
		simulated, err := definitionServiceForTest(repo).SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.TemplateSimulationInput{
			DraftRevision: draft.DraftRevision, TypeID: source.TypeID, RoleAssignments: assignments,
			Steps:                       []store.TemplateSimulationStep{{ActorID: admin.MemberID, NodeID: "prepare", Action: "confirm"}},
			CompletedNodeDeliverableIDs: map[string][]string{"proof-a": {"proof-a"}, "proof-b": {"proof-b"}, "proof-c": {"proof-c"}},
		})
		must(t, err)
		if simulated.NodeFlow == nil || len(simulated.Steps) != 1 || !simulated.Steps[0].Accepted ||
			live.Status != "active" || simulated.Status != live.Status {
			t.Fatalf("task proof should hold only the last completion: live=%q simulated=%+v", live.Status, simulated)
		}
		for id, want := range map[string]string{"proof-a": "completed", "proof-b": "completed", "proof-c": "active"} {
			for _, result := range []store.RecordNodeFlow{live, *simulated.NodeFlow} {
				if node := requireNodeState(t, result, id, want); len(node.ConfirmedMemberIDs) != 0 {
					t.Fatalf("automatic node has a human confirmation: %+v", node)
				}
			}
		}
		var completed string
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE(string_agg(payload #>> '{data,nodeId}', ',' ORDER BY position), '') FROM event_outbox
			WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.node_completed'
			AND payload #>> '{resource,id}'=$3 AND payload #>> '{data,completionTrigger}'='deliverables'`,
			admin.TenantID, project.ID, source.ID).Scan(&completed))
		if completed != "proof-b,proof-a" {
			t.Fatalf("unexpected automatic completion event order: %q", completed)
		}
	})
}

func TestDeliverableAutomaticNodeCrossSpacePrerequisiteOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.AttachCrossSpaceForTest(newDefinitionTestStore(openProjectModelTestDB(t, ctx)))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	const direction = store.CrossSpaceSyncSourceToTarget
	const flowID, nodeID = "proof-flow", "proof-gate"
	project := func(name string, config store.ProjectDefinition) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name+"空间")
		must(t, err)
		config.Revision = 1
		release := publishDefinitionFixture(t, repo, owner, space.ID, config)
		item, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return item
	}
	source := project("跨空间交付来源", sampleProjectDefinition())
	targetConfig := sampleProjectDefinition()
	targetConfig.Types[0].WorkflowIDs = append(targetConfig.Types[0].WorkflowIDs, flowID)
	targetConfig.Types[0].ActionPolicy = &store.WorkItemActionPolicy{Transition: &store.WorkItemActionRule{Creator: true}}
	targetConfig.Types[1].WorkflowIDs = []string{"regular"}
	targetConfig.Types[1].DefaultWorkflowID = "regular"
	targetConfig.Workflows = append(targetConfig.Workflows, store.ProjectWorkflow{ID: flowID, Key: flowID, Name: "交付验收流", InitialStatusID: "open",
		Statuses: []store.WorkflowStatus{{ID: "open", Name: "待开始", Category: "todo"}, {ID: "active", Name: "处理中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"}},
		NodeFlow: &store.ProjectNodeFlow{StartNodeID: nodeID, InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []store.ProjectWorkflowNode{{ID: nodeID, Name: "交付验收", Completion: "automatic", AutoCompleteOnDeliverables: true,
				PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{
					ID: "evidence", TargetTypeID: "requirement", Title: "本地验收证据", RequireCompletion: true,
				}}}}}},
	})
	target := project("跨空间交付接收", targetConfig)
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), target.ID, editor.MemberID, "editor")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "外部交付前置", ReverseName: "依赖来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{flowID}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []store.CrossSpaceFlowRule{{Name: "外部交付完成", Mode: store.CrossSpaceFlowPrerequisite,
			Source: store.CrossSpaceFlowSource{WorkflowID: "regular", Kind: store.CrossSpaceFlowStatusTransition, FromStatusID: "open", ToStatusID: "closed"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: flowID, NodeID: nodeID}}},
	})
	must(t, err)

	for _, remoteFirst := range []bool{true, false} {
		name := "local proof arrives first"
		if remoteFirst {
			name = "remote prerequisite arrives first"
		}
		t.Run(name, func(t *testing.T) {
			origin, err := createRecordForTest(repo, ctx, owner, source.ID, store.CreateRecordInput{TypeID: "bug", WorkflowID: "regular", Title: "外部依赖"}, "")
			must(t, err)
			receiver, err := createRecordForTest(repo, ctx, owner, target.ID, store.CreateRecordInput{TypeID: "bug", WorkflowID: flowID, Title: "本地验收"}, "")
			must(t, err)
			_, err = repo.ActOnRecordNode(ctx, editor, target.ID, receiver.ID, nodeID, store.RecordNodeActionInput{
				Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "confirm",
			})
			requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
			_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), source.ID, origin.ID, store.CreateCrossSpaceRecordLinkInput{
				RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: receiver.ID,
			})
			must(t, err)
			plan, err := store.PlanningForTest(repo).RecordPlan(ctx, owner, target.ID, receiver.ID)
			must(t, err)
			index := slices.IndexFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.NodeID == nodeID })
			if index < 0 || len(plan.Rows[index].GeneratedDeliverables) != 1 {
				t.Fatalf("expected one generated deliverable at the automatic node: %+v", plan.Rows)
			}
			proof, err := readWorkItemRecord(repo, ctx, owner, target.ID, plan.Rows[index].GeneratedDeliverables[0].RecordID)
			must(t, err)
			closeRecord := func(projectID string, record store.Record) {
				t.Helper()
				status := "closed"
				_, err := updateRecordForTest(repo, ctx, owner, projectID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &status})
				must(t, err)
			}
			assertState := func(state string) {
				t.Helper()
				current, err := repo.RecordNodeFlow(ctx, owner, target.ID, receiver.ID)
				must(t, err)
				node := requireNodeState(t, current, nodeID, state)
				if node.Attempt != 1 || len(node.ConfirmedMemberIDs) != 0 {
					t.Fatalf("unexpected cross-space automatic node attempt or votes: %+v", node)
				}
			}
			closeRemote := func() {
				t.Helper()
				closeRecord(source.ID, origin)
				for i := 0; i < 10; i++ {
					worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
					must(t, err)
					if !worked {
						if i == 0 {
							t.Fatal("external prerequisite produced no worker wake")
						}
						return
					}
				}
				t.Fatal("cross-space worker did not drain")
			}
			assertState("active")
			if remoteFirst {
				closeRemote()
				assertState("active")
				closeRecord(target.ID, proof)
			} else {
				closeRecord(target.ID, proof)
				assertState("active")
				closeRemote()
			}
			assertState("completed")
		})
	}
}
