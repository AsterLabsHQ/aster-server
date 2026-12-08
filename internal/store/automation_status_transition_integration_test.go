package store_test

import (
	"database/sql"
	"net/http"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestAutomationStatusTransitionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "自动化直接状态流转")
	must(t, err)
	const kind, workflow, alternate, ruleID = "story", "standard", "alternate", "advance-review"
	statuses := []store.WorkflowStatus{
		{ID: "open", Name: "待处理", Category: "todo"}, {ID: "review", Name: "待验收", Category: "in_progress"},
		{ID: "parked", Name: "搁置", Category: "in_progress"}, {ID: "closed", Name: "已关闭", Category: "done"},
	}
	flow := func(id string) store.ProjectWorkflow {
		return store.ProjectWorkflow{ID: id, Key: id, Name: id, InitialStatusID: "open", Statuses: statuses, Transitions: []store.ProjectWorkflowTransition{
			{From: "open", To: "review"}, {From: "review", To: "closed"}, {From: "review", To: "parked"}, {From: "parked", To: "closed"},
			{From: "parked", To: "review"},
		}}
	}
	first := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{Revision: 1,
		Types:     []store.ProjectWorkItemType{{ID: kind, Key: kind, Name: "事项", WorkflowIDs: []string{workflow, alternate}, DefaultWorkflowID: workflow}},
		Workflows: []store.ProjectWorkflow{flow(workflow), flow(alternate)},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "直接流转验收", SpaceID: space.ID}, first.Revision)
	must(t, err)
	credential := installStatusAutomationApp(t, repo, admin, project)
	application := issueEventTestPrincipal(t, repo, credential, nil)
	input := store.AutomationRuleInput{Name: "自动关闭验收事项", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.status_changed", TypeID: kind},
		Action:  store.AutomationAction{Kind: "transition_status", WorkflowID: workflow, FromStatusID: "review", ToStatusID: "closed"},
	}
	bad := input
	bad.Action.FromStatusID = "open"
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, bad)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	rule, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, input)
	must(t, err)
	if !rule.Enabled || rule.Action.Kind != input.Action.Kind || rule.Action.WorkflowID != workflow || rule.Action.FromStatusID != "review" || rule.Action.ToStatusID != "closed" {
		t.Fatalf("rule did not preserve its configured edge: %+v", rule)
	}
	create := func(name, flowID string) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind, Title: name, WorkflowID: flowID}, "")
		must(t, err)
		return row
	}
	status := func(row store.Record, target string) store.Record {
		t.Helper()
		updated, err := updateRecordForTest(repo, ctx, admin, project.ID, row.ID, store.UpdateRecordInput{Revision: row.Revision, Status: &target})
		must(t, err)
		return updated
	}
	read := func(id string) store.Record {
		t.Helper()
		row, err := readWorkItemRecord(repo, ctx, admin, project.ID, id)
		must(t, err)
		return row
	}
	const changed = "work_item.status_changed"
	readyTrigger := status(create("保持旧流程定义的事项", workflow), "review")
	title := "验收期间更新标题"
	ready, err := updateRecordForTest(repo, ctx, admin, project.ID, readyTrigger.ID, store.UpdateRecordInput{Revision: readyTrigger.Revision, Title: &title})
	must(t, err)
	staleTrigger := status(create("处理前离开源状态", workflow), "review")
	stale := status(staleTrigger, "parked")
	other := status(create("使用其他流程", alternate), "review")
	firstEntry := status(create("处理前离开并再次进入源状态", workflow), "review")
	left := status(firstEntry, "parked")
	reentered := status(left, "review")
	readyEvent := statusAutomationEventID(t, db, admin, project, readyTrigger, changed)
	staleEvent := statusAutomationEventID(t, db, admin, project, staleTrigger, changed)
	otherEvent := statusAutomationEventID(t, db, admin, project, other, changed)
	firstEntryEvent := statusAutomationEventID(t, db, admin, project, firstEntry, changed)
	leftEvent := statusAutomationEventID(t, db, admin, project, left, changed)
	reenteredEvent := statusAutomationEventID(t, db, admin, project, reentered, changed)

	// Existing records keep the valid edge even after the latest version removes it.
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	for i := range draft.Workflows {
		if draft.Workflows[i].ID == workflow {
			draft.Workflows[i].Transitions = []store.ProjectWorkflowTransition{{From: "open", To: "review"}, {From: "review", To: "parked"}, {From: "parked", To: "closed"}}
		}
	}
	newRelease := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, newRelease.Revision)
	must(t, err)
	if actual := read(ready.ID); actual.WorkflowID != workflow {
		t.Fatalf("existing record lost its workflow pin: %+v", actual)
	}
	closed := "closed"
	_, err = updateRecordForTest(repo, ctx, application, project.ID, ready.ID, store.UpdateRecordInput{Revision: ready.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	var beforeOutbox int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&beforeOutbox))
	for _, trial := range []struct{ eventID, recordID, status, reason string }{
		{readyEvent, ready.ID, "would_apply", ""},
		{staleEvent, stale.ID, "skipped", "transition_source_mismatch"},
		{otherEvent, other.ID, "skipped", "transition_source_mismatch"},
		{firstEntryEvent, reentered.ID, "skipped", "transition_source_mismatch"},
		{reenteredEvent, reentered.ID, "would_apply", ""},
	} {
		preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: trial.eventID})
		must(t, err)
		if preview.Status != trial.status || preview.ReasonCode != trial.reason || preview.SourceRecordID != trial.recordID || preview.ActionKind != input.Action.Kind {
			t.Fatalf("unexpected preview for %s: %+v", trial.recordID, preview)
		}
	}
	page, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
	must(t, err)
	var afterOutbox int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&afterOutbox))
	if actual := read(ready.ID); actual.Revision != ready.Revision || actual.Status != ready.Status || len(page.Items) != 0 || beforeOutbox != afterOutbox {
		t.Fatalf("preview changed the record, wrote a receipt or emitted an event: record=%+v receipts=%+v outbox=%d->%d", actual, page.Items, beforeOutbox, afterOutbox)
	}

	setWorkerProjectRecycled(t, ctx, db, admin, project.ID, true)
	worked, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
	must(t, err)
	if worked {
		t.Fatal("event automation consumed work from a recycled project")
	}
	setWorkerProjectRecycled(t, ctx, db, admin, project.ID, false)
	setWorkerSpaceRecycled(t, ctx, db, admin, space.ID, true)
	worked, err = store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
	must(t, err)
	if worked {
		t.Fatal("event automation consumed work in a recycled space")
	}
	setWorkerSpaceRecycled(t, ctx, db, admin, space.ID, false)
	drainAutomation(t, ctx, repo)
	actual := read(ready.ID)
	if actual.Status != closed || actual.Revision != ready.Revision+1 {
		t.Fatalf("configured status edge did not apply once: %+v", actual)
	}
	if result := read(reentered.ID); result.Status != closed || result.Revision != reentered.Revision+1 {
		t.Fatalf("new status occurrence was not processed exactly once: %+v", result)
	}
	for _, unchanged := range []store.Record{stale, other} {
		if actual := read(unchanged.ID); actual.Status != unchanged.Status || actual.Revision != unchanged.Revision {
			t.Fatalf("source-mismatch action changed a record: %+v", actual)
		}
	}
	page, err = store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 7 {
		t.Fatalf("expected one run for each of the seven member transitions and no self-reentry: %+v", page.Items)
	}
	wantedStatus := map[string]string{readyEvent: "succeeded", staleEvent: "skipped", otherEvent: "skipped",
		firstEntryEvent: "skipped", leftEvent: "skipped", reenteredEvent: "succeeded",
		statusAutomationEventID(t, db, admin, project, stale, changed): "skipped"}
	wantedResult := map[string]string{readyEvent: ready.ID, reenteredEvent: reentered.ID}
	var runID string
	for _, run := range page.Items {
		if run.Status != wantedStatus[run.EventID] {
			t.Fatalf("unexpected receipt: %+v", run)
		}
		delete(wantedStatus, run.EventID)
		if run.Status == "succeeded" {
			if run.ResultRecordID != wantedResult[run.EventID] || run.SourceRecordID != wantedResult[run.EventID] || run.ReasonCode != "" {
				t.Fatalf("successful receipt lost the source/result identity: %+v", run)
			}
			if run.EventID == readyEvent {
				runID = run.ID
			}
		} else if run.ResultRecordID != "" || run.ReasonCode != "transition_source_mismatch" {
			t.Fatalf("source-mismatch result was not a skipped receipt: %+v", run)
		}
	}
	resultEvent := statusAutomationEventID(t, db, admin, project, actual, changed)
	var internalActor, customerActor, installation, automationRun, previous, next string
	var safeCustomer bool
	must(t, db.QueryRowContext(ctx, `SELECT o.payload #>> '{actor,kind}', o.customer_payload #>> '{actor,kind}',
		o.payload #>> '{actor,installationId}', COALESCE(a.actor_automation_run_id,''), o.payload #>> '{data,previousStatus}', o.payload #>> '{data,status}',
		o.customer_payload #>> '{actor,automationRunId}' IS NULL AND a.actor_member_id IS NULL
		FROM event_outbox o JOIN audit_events a ON a.id=o.event_id WHERE o.event_id=$1`, resultEvent).
		Scan(&internalActor, &customerActor, &installation, &automationRun, &previous, &next, &safeCustomer))
	if internalActor != "application" || customerActor != "application" || installation != credential.Installation.ID || runID == "" ||
		automationRun != runID || previous != "review" || next != closed || !safeCustomer {
		t.Fatalf("status event lost its installed application actor or leaked private provenance: actor=%s customer=%s previous=%s next=%s safe=%t",
			internalActor, customerActor, previous, next, safeCustomer)
	}
	_, err = store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: resultEvent})
	requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
}

func TestAutomationStatusTransitionGuardsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "状态流转运行权限")
	must(t, err)
	statuses := []store.WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"}}
	flow := func(id string, edge store.ProjectWorkflowTransition) store.ProjectWorkflow {
		edge.From, edge.To = "open", "closed"
		return store.ProjectWorkflow{ID: id, Key: id, Name: id, InitialStatusID: "open", Statuses: statuses, Transitions: []store.ProjectWorkflowTransition{edge}}
	}
	first := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "plan", Key: "plan", Name: "计划"},
			{ID: "role-issue", Key: "role-issue", Name: "角色门禁", WorkflowIDs: []string{"role-flow"}, DefaultWorkflowID: "role-flow", RoleIDs: []string{"approver"}},
			{ID: "form-issue", Key: "form-issue", Name: "表单门禁", WorkflowIDs: []string{"form-flow"}, DefaultWorkflowID: "form-flow", FieldBindings: []store.ProjectFieldBinding{{FieldID: "note"}}},
			{ID: "acl-issue", Key: "acl-issue", Name: "操作权限", WorkflowIDs: []string{"routine"}, DefaultWorkflowID: "routine"},
			{ID: "task", Key: "task", Name: "任务", IsTask: true, WorkflowIDs: []string{"routine"}, DefaultWorkflowID: "routine"},
		},
		Roles:  []store.ProjectRoleDefinition{{ID: "approver", Key: "approver", Name: "审批人"}},
		Fields: []store.ProjectField{{ID: "note", Key: "note", Name: "关闭意见", Kind: "text"}},
		Forms: []store.ProjectForm{{ID: "close-note", Key: "close-note", Name: "关闭意见表单", TypeID: "form-issue", Context: "transition",
			Fields: []store.ProjectFormField{{FieldID: "note", Required: true}}}},
		Workflows: []store.ProjectWorkflow{
			flow("routine", store.ProjectWorkflowTransition{}), flow("role-flow", store.ProjectWorkflowTransition{RoleIDs: []string{"approver"}}),
			flow("form-flow", store.ProjectWorkflowTransition{FormID: "close-note"}),
		},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "状态自动化权限验收", SpaceID: space.ID}, first.Revision)
	must(t, err)
	credential := installStatusAutomationApp(t, repo, admin, project)
	makerule := func(typeID, flowID string) {
		t.Helper()
		_, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, typeID, store.AutomationRuleInput{Name: "关闭 " + typeID,
			InstallationID: credential.Installation.ID, Enabled: true,
			Trigger: store.AutomationTrigger{EventType: "work_item.updated", TypeID: typeID},
			Action:  store.AutomationAction{Kind: "transition_status", WorkflowID: flowID, FromStatusID: "open", ToStatusID: "closed"},
		})
		must(t, err)
	}
	create := func(typeID, ownerID, name string) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: typeID, OwnerID: ownerID, Title: name}
		if typeID == "role-issue" {
			input.RoleAssignments = map[string][]string{"approver": {admin.MemberID}}
		}
		row, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return row
	}
	role := create("role-issue", "", "历史角色门禁")
	form := create("form-issue", "", "历史表单门禁")
	root := create("plan", "", "依赖计划")
	predecessor := create("task", root.ID, "未完成前置")
	dependent := create("task", root.ID, "等待前置的后续任务")
	linked, err := store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, admin, project.ID, root.ID, dependent.ID, store.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+dependent.ID), Set: []store.TaskDependency{{PredecessorID: predecessor.ID, Kind: "finish_to_finish"}},
	})
	must(t, err)
	dependent.Revision = linked.Revision
	makerule("acl-issue", "routine")
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	for i, definition := range draft.Workflows {
		if definition.ID == "role-flow" || definition.ID == "form-flow" {
			draft.Workflows[i].Transitions = []store.ProjectWorkflowTransition{{From: "open", To: "closed"}}
		}
	}
	for i, definition := range draft.Types {
		if definition.ID == "acl-issue" {
			draft.Types[i].ActionPolicy = &store.WorkItemActionPolicy{Transition: &store.WorkItemActionRule{Creator: true}}
		}
	}
	current := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, current.Revision)
	must(t, err)
	makerule("role-issue", "role-flow")
	makerule("form-issue", "form-flow")
	makerule("task", "routine")
	acl := create("acl-issue", "", "当前操作门禁")
	checks := []struct {
		record store.Record
		code   string
	}{
		{role, "transition_role_required"}, {form, "transition_required_field"},
		{acl, "record_action_forbidden"}, {dependent, "task_predecessors_incomplete_for_finish"},
	}
	for i, check := range checks {
		title := check.record.Title + "待自动化处理"
		row, err := updateRecordForTest(repo, ctx, admin, project.ID, check.record.ID, store.UpdateRecordInput{Revision: check.record.Revision, Title: &title})
		must(t, err)
		checks[i].record = row
		eventID := statusAutomationEventID(t, db, admin, project, row, "work_item.updated")
		preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, row.TypeID, automationkit.AutomationPreviewInput{EventID: eventID})
		must(t, err)
		if preview.Status != "failed" || preview.ReasonCode != check.code {
			t.Fatalf("preview bypassed guard %q: %+v", check.code, preview)
		}
	}
	drainAutomation(t, ctx, repo)
	for _, check := range checks {
		row, err := readWorkItemRecord(repo, ctx, admin, project.ID, check.record.ID)
		must(t, err)
		if row.Status != "open" || row.Revision != check.record.Revision || len(row.Values["note"]) != 0 {
			t.Fatalf("failed automation modified its source: %+v", row)
		}
		page, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, row.TypeID, automationkit.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].Status != "failed" || page.Items[0].ReasonCode != check.code ||
			page.Items[0].SourceRecordID != row.ID || page.Items[0].ResultRecordID != "" {
			t.Fatalf("unexpected guarded action receipts for %q: %+v", check.code, page.Items)
		}
	}
}

func TestAutomationStatusTransitionDeliverableCausationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "状态流转及系统完成来源")
	must(t, err)
	const reviewKind, evidenceKind = "review", "evidence"
	const reviewFlow, evidenceFlow, proofNode = "review-flow", "evidence-flow", "verify"
	statuses := []store.WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}, {ID: "active", Name: "处理中", Category: "in_progress"},
		{ID: "closed", Name: "已关闭", Category: "done"}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: reviewKind, Key: reviewKind, Name: "评审", WorkflowIDs: []string{reviewFlow}, DefaultWorkflowID: reviewFlow},
			{ID: evidenceKind, Key: evidenceKind, Name: "凭证", WorkflowIDs: []string{evidenceFlow}, DefaultWorkflowID: evidenceFlow},
		},
		Workflows: []store.ProjectWorkflow{
			{ID: reviewFlow, Key: reviewFlow, Name: "评审流程", InitialStatusID: "open", Statuses: statuses,
				NodeFlow: &store.ProjectNodeFlow{StartNodeID: proofNode, InProgressStatusID: "active", CompletedStatusID: "closed",
					Nodes: []store.ProjectWorkflowNode{{ID: proofNode, Name: "验证", Completion: "automatic", AutoCompleteOnDeliverables: true,
						PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{
							ID: "verification-evidence", TargetTypeID: evidenceKind, Title: "评审凭证", RequireCompletion: true,
						}}}}}}},
			{ID: evidenceFlow, Key: evidenceFlow, Name: "凭证流程", InitialStatusID: "open", Statuses: []store.WorkflowStatus{statuses[0], statuses[2]},
				Transitions: []store.ProjectWorkflowTransition{{From: "open", To: "closed"}}},
		},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "状态自动化因果验收", SpaceID: space.ID}, release.Revision)
	must(t, err)
	credential := installStatusAutomationApp(t, repo, admin, project)
	const transitionRule, downstreamRule = "complete-evidence", "follow-review"
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, transitionRule, store.AutomationRuleInput{
		Name: "自动关闭已生成凭证", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: evidenceKind},
		Action:  store.AutomationAction{Kind: "transition_status", WorkflowID: evidenceFlow, FromStatusID: "open", ToStatusID: "closed"},
	})
	must(t, err)
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, downstreamRule, store.AutomationRuleInput{
		Name: "独立完成评审后建立后续事项", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.node_completed", TypeID: reviewKind, WorkflowID: reviewFlow, NodeID: proofNode},
		Action:  store.AutomationAction{Kind: "create_record", TypeID: reviewKind, Title: "后续评审"},
	})
	must(t, err)
	source, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: reviewKind, Title: "需凭证验证的评审"}, "")
	must(t, err)
	plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, source.ID)
	must(t, err)
	var evidenceID string
	for _, row := range plan.Rows {
		if row.NodeID == proofNode && len(row.GeneratedDeliverables) == 1 && row.GeneratedDeliverables[0].Status == "open" {
			evidenceID = row.GeneratedDeliverables[0].RecordID
		}
	}
	if evidenceID == "" {
		t.Fatal("active node did not have one incomplete generated deliverable")
	}
	drainAutomation(t, ctx, repo)
	flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, source.ID)
	must(t, err)
	if node := requireNodeState(t, flow, proofNode, "completed"); flow.Status != "closed" || len(node.ConfirmedMemberIDs) != 0 {
		t.Fatalf("completing the generated proof did not finish its source with zero votes: %+v", flow)
	}
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, transitionRule, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "succeeded" || runs.Items[0].ResultRecordID != evidenceID {
		t.Fatalf("unexpected proof transition receipts: %+v", runs.Items)
	}
	var eventID, causedByRun, actorKind, customerTrigger string
	var safeActor bool
	must(t, db.QueryRowContext(ctx, `SELECT a.id, COALESCE(a.caused_by_automation_run_id,''), o.payload #>> '{actor,kind}',
		COALESCE(o.customer_payload #>> '{data,completionTrigger}',''), a.actor_automation_run_id IS NULL
		AND a.actor_member_id IS NULL AND o.customer_payload #>> '{actor,automationRunId}' IS NULL
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id,a.event_type)=($1,$2,$3,'work_item.node_completed')`, admin.TenantID, project.ID, source.ID).
		Scan(&eventID, &causedByRun, &actorKind, &customerTrigger, &safeActor))
	if causedByRun != runs.Items[0].ID || actorKind != "system" || customerTrigger != "deliverables" || !safeActor {
		t.Fatalf("system node completion lost private causation or public metadata: cause=%s actor=%s trigger=%s safe=%t", causedByRun, actorKind, customerTrigger, safeActor)
	}
	downstream, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, downstreamRule, automationkit.RecordPageQuery{})
	must(t, err)
	if len(downstream.Items) != 0 {
		t.Fatalf("system-derived event re-entered automation: %+v", downstream.Items)
	}
	_, err = store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, downstreamRule, automationkit.AutomationPreviewInput{EventID: eventID})
	requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
}

func installStatusAutomationApp(t *testing.T, repo *store.Store, admin store.Principal, project store.Project) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	return installLinkTestApplication(t, repo, admin, project, "状态流转执行身份", "editor",
		[]string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
}

func statusAutomationEventID(t *testing.T, db *sql.DB, admin store.Principal, project store.Project, record store.Record, eventType string) string {
	t.Helper()
	var id string
	must(t, db.QueryRowContext(t.Context(), `SELECT event_id FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,$3)
		AND payload #>> '{resource,id}'=$4 AND (payload #>> '{resource,revision}')::bigint=$5`,
		admin.TenantID, project.ID, eventType, record.ID, record.Revision).Scan(&id))
	return id
}
