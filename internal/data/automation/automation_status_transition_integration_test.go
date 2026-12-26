package automation_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationStatusTransitionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "自动化直接状态流转")
	must(t, err)
	const kind, workflow, alternate, ruleID = "story", "standard", "alternate", "advance-review"
	statuses := []configmodel.WorkflowStatus{
		{ID: "open", Name: "待处理", Category: "todo"}, {ID: "review", Name: "待验收", Category: "in_progress"},
		{ID: "parked", Name: "搁置", Category: "in_progress"}, {ID: "closed", Name: "已关闭", Category: "done"},
	}
	flow := func(id string) configmodel.ProjectWorkflow {
		return configmodel.ProjectWorkflow{ID: id, Key: id, Name: id, InitialStatusID: "open", Statuses: statuses, Transitions: []configmodel.ProjectWorkflowTransition{
			{From: "open", To: "review"}, {From: "review", To: "closed"}, {From: "review", To: "parked"}, {From: "parked", To: "closed"},
			{From: "parked", To: "review"},
		}}
	}
	definition := configmodel.ProjectDefinition{Revision: 1,
		Types:     []configmodel.ProjectWorkItemType{{ID: kind, Key: kind, Name: "事项", WorkflowIDs: []string{workflow, alternate}, DefaultWorkflowID: workflow}},
		Workflows: []configmodel.ProjectWorkflow{flow(workflow), flow(alternate)},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{Name: "直接流转验收", SpaceID: space.ID}, definition)
	must(t, err)
	credential := installStatusAutomationApp(t, world, admin, project)
	application := issueEventTestPrincipal(t, world, credential, nil)
	input := automationmodel.AutomationRuleInput{Name: "自动关闭验收事项", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.status_changed", TypeID: kind},
		Action:  automationmodel.AutomationAction{Kind: "transition_status", WorkflowID: workflow, FromStatusID: "review", ToStatusID: "closed"},
	}
	bad := input
	bad.Action.FromStatusID = "open"
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, bad)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	rule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	must(t, err)
	if !rule.Enabled || rule.Action.Kind != input.Action.Kind || rule.Action.WorkflowID != workflow || rule.Action.FromStatusID != "review" || rule.Action.ToStatusID != "closed" {
		t.Fatalf("rule did not preserve its configured edge: %+v", rule)
	}
	create := func(name, flowID string) workitemmodel.Record {
		t.Helper()
		row, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: name, WorkflowID: flowID}, "")
		must(t, err)
		return row
	}
	status := func(row workitemmodel.Record, target string) workitemmodel.Record {
		t.Helper()
		updated, err := world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, row.ID, workitemtx.UpdateRecordTxInput{Revision: row.Revision, Status: &target})
		must(t, err)
		return updated
	}
	read := func(id string) workitemmodel.Record {
		t.Helper()
		row, err := world.WorkItems.Record(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		return row
	}
	const changed = "work_item.status_changed"
	readyTrigger := status(create("保持旧流程定义的事项", workflow), "review")
	title := "验收期间更新标题"
	ready, err := world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, readyTrigger.ID, workitemtx.UpdateRecordTxInput{Revision: readyTrigger.Revision, Title: &title})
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
	draft := readAutomationProjectDefinition(t, world, admin, project.ID)
	for i := range draft.Workflows {
		if draft.Workflows[i].ID == workflow {
			draft.Workflows[i].Transitions = []configmodel.ProjectWorkflowTransition{{From: "open", To: "review"}, {From: "review", To: "parked"}, {From: "parked", To: "closed"}}
		}
	}
	publishAutomationProjectDefinition(t, world, admin, project.ID, draft)
	if actual := read(ready.ID); actual.WorkflowID != workflow {
		t.Fatalf("existing record lost its workflow pin: %+v", actual)
	}
	closed := "closed"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(application), project.ID, ready.ID, workitemtx.UpdateRecordTxInput{Revision: ready.Revision, Status: &closed})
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
		preview, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: trial.eventID})
		must(t, err)
		if preview.Status != trial.status || preview.ReasonCode != trial.reason || preview.SourceRecordID != trial.recordID || preview.ActionKind != input.Action.Kind {
			t.Fatalf("unexpected preview for %s: %+v", trial.recordID, preview)
		}
	}
	page, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
	must(t, err)
	var afterOutbox int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&afterOutbox))
	if actual := read(ready.ID); actual.Revision != ready.Revision || actual.Status != ready.Status || len(page.Items) != 0 || beforeOutbox != afterOutbox {
		t.Fatalf("preview changed the record, wrote a receipt or emitted an event: record=%+v receipts=%+v outbox=%d->%d", actual, page.Items, beforeOutbox, afterOutbox)
	}

	setWorkerProjectRecycled(t, ctx, db, admin, project.ID, true)
	worked, err := world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if worked {
		t.Fatal("event automation consumed work from a recycled project")
	}
	setWorkerProjectRecycled(t, ctx, db, admin, project.ID, false)
	setWorkerSpaceRecycled(t, ctx, db, admin, space.ID, true)
	worked, err = world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if worked {
		t.Fatal("event automation consumed work in a recycled space")
	}
	setWorkerSpaceRecycled(t, ctx, db, admin, space.ID, false)
	drainAutomation(t, ctx, world)
	actual := read(ready.ID)
	if actual.Status != closed || actual.Revision != ready.Revision+1 {
		t.Fatalf("configured status edge did not apply once: %+v", actual)
	}
	if result := read(reentered.ID); result.Status != closed || result.Revision != reentered.Revision+1 {
		t.Fatalf("new status occurrence was not processed exactly once: %+v", result)
	}
	for _, unchanged := range []workitemmodel.Record{stale, other} {
		if actual := read(unchanged.ID); actual.Status != unchanged.Status || actual.Revision != unchanged.Revision {
			t.Fatalf("source-mismatch action changed a record: %+v", actual)
		}
	}
	page, err = world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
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
	_, err = world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: resultEvent})
	requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
}

func TestAutomationStatusTransitionGuardsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "状态流转运行权限")
	must(t, err)
	statuses := []configmodel.WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"}}
	flow := func(id string, edge configmodel.ProjectWorkflowTransition) configmodel.ProjectWorkflow {
		edge.From, edge.To = "open", "closed"
		return configmodel.ProjectWorkflow{ID: id, Key: id, Name: id, InitialStatusID: "open", Statuses: statuses, Transitions: []configmodel.ProjectWorkflowTransition{edge}}
	}
	definition := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "plan", Key: "plan", Name: "计划"},
			{ID: "role-issue", Key: "role-issue", Name: "角色门禁", WorkflowIDs: []string{"role-flow"}, DefaultWorkflowID: "role-flow", RoleIDs: []string{"approver"}},
			{ID: "form-issue", Key: "form-issue", Name: "表单门禁", WorkflowIDs: []string{"form-flow"}, DefaultWorkflowID: "form-flow", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "note"}}},
			{ID: "acl-issue", Key: "acl-issue", Name: "操作权限", WorkflowIDs: []string{"routine"}, DefaultWorkflowID: "routine"},
			{ID: "task", Key: "task", Name: "任务", IsTask: true, WorkflowIDs: []string{"routine"}, DefaultWorkflowID: "routine"},
		},
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "approver", Key: "approver", Name: "审批人"}},
		Fields: []configmodel.ProjectField{{ID: "note", Key: "note", Name: "关闭意见", Kind: "text"}},
		Forms: []configmodel.ProjectForm{{ID: "close-note", Key: "close-note", Name: "关闭意见表单", TypeID: "form-issue", Context: "transition",
			Fields: []configmodel.ProjectFormField{{FieldID: "note", Required: true}}}},
		Workflows: []configmodel.ProjectWorkflow{
			flow("routine", configmodel.ProjectWorkflowTransition{}), flow("role-flow", configmodel.ProjectWorkflowTransition{RoleIDs: []string{"approver"}}),
			flow("form-flow", configmodel.ProjectWorkflowTransition{FormID: "close-note"}),
		},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{Name: "状态自动化权限验收", SpaceID: space.ID}, definition)
	must(t, err)
	credential := installStatusAutomationApp(t, world, admin, project)
	makerule := func(typeID, flowID string) {
		t.Helper()
		_, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, typeID, automationmodel.AutomationRuleInput{Name: "关闭 " + typeID,
			InstallationID: credential.Installation.ID, Enabled: true,
			Trigger: automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: typeID},
			Action:  automationmodel.AutomationAction{Kind: "transition_status", WorkflowID: flowID, FromStatusID: "open", ToStatusID: "closed"},
		})
		must(t, err)
	}
	create := func(typeID, ownerID, name string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: typeID, OwnerID: ownerID, Title: name}
		if typeID == "role-issue" {
			input.RoleAssignments = map[string][]string{"approver": {admin.MemberID}}
		}
		row, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, input, "")
		must(t, err)
		return row
	}
	role := create("role-issue", "", "历史角色门禁")
	form := create("form-issue", "", "历史表单门禁")
	root := create("plan", "", "依赖计划")
	predecessor := create("task", root.ID, "未完成前置")
	dependent := create("task", root.ID, "等待前置的后续任务")
	linked, err := world.Planning.UpdateRecordPlanTaskDependencies(ctx, planningmodel.Actor{Subject: actorSubject(admin)}, project.ID, root.ID, dependent.ID, planningmodel.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevision(t, world, admin, project.ID, root.ID, "record:"+dependent.ID), Set: []planningmodel.TaskDependency{{PredecessorID: predecessor.ID, Kind: "finish_to_finish"}},
	})
	must(t, err)
	dependent.Revision = linked.Revision
	makerule("acl-issue", "routine")
	draft := readAutomationProjectDefinition(t, world, admin, project.ID)
	for i, definition := range draft.Workflows {
		if definition.ID == "role-flow" || definition.ID == "form-flow" {
			draft.Workflows[i].Transitions = []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed"}}
		}
	}
	for i, definition := range draft.Types {
		if definition.ID == "acl-issue" {
			draft.Types[i].ActionPolicy = &configmodel.WorkItemActionPolicy{Transition: &configmodel.WorkItemActionRule{Creator: true}}
		}
	}
	publishAutomationProjectDefinition(t, world, admin, project.ID, draft)
	makerule("role-issue", "role-flow")
	makerule("form-issue", "form-flow")
	makerule("task", "routine")
	acl := create("acl-issue", "", "当前操作门禁")
	checks := []struct {
		record workitemmodel.Record
		code   string
	}{
		{role, "transition_role_required"}, {form, "transition_required_field"},
		{acl, "record_action_forbidden"}, {dependent, "task_predecessors_incomplete_for_finish"},
	}
	for i, check := range checks {
		title := check.record.Title + "待自动化处理"
		row, err := world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, check.record.ID, workitemtx.UpdateRecordTxInput{Revision: check.record.Revision, Title: &title})
		must(t, err)
		checks[i].record = row
		eventID := statusAutomationEventID(t, db, admin, project, row, "work_item.updated")
		preview, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, row.TypeID, automationmodel.AutomationPreviewInput{EventID: eventID})
		must(t, err)
		if preview.Status != "failed" || preview.ReasonCode != check.code {
			t.Fatalf("preview bypassed guard %q: %+v", check.code, preview)
		}
	}
	drainAutomation(t, ctx, world)
	for _, check := range checks {
		row, err := world.WorkItems.Record(ctx, workItemActor(admin), project.ID, check.record.ID)
		must(t, err)
		if row.Status != "open" || row.Revision != check.record.Revision || len(row.Values["note"]) != 0 {
			t.Fatalf("failed automation modified its source: %+v", row)
		}
		page, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, row.TypeID, automationmodel.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].Status != "failed" || page.Items[0].ReasonCode != check.code ||
			page.Items[0].SourceRecordID != row.ID || page.Items[0].ResultRecordID != "" {
			t.Fatalf("unexpected guarded action receipts for %q: %+v", check.code, page.Items)
		}
	}
}

func TestAutomationStatusTransitionDeliverableCausationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "状态流转及系统完成来源")
	must(t, err)
	const reviewKind, evidenceKind = "review", "evidence"
	const reviewFlow, evidenceFlow, proofNode = "review-flow", "evidence-flow", "verify"
	statuses := []configmodel.WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}, {ID: "active", Name: "处理中", Category: "in_progress"},
		{ID: "closed", Name: "已关闭", Category: "done"}}
	definition := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: reviewKind, Key: reviewKind, Name: "评审", WorkflowIDs: []string{reviewFlow}, DefaultWorkflowID: reviewFlow},
			{ID: evidenceKind, Key: evidenceKind, Name: "凭证", WorkflowIDs: []string{evidenceFlow}, DefaultWorkflowID: evidenceFlow},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: reviewFlow, Key: reviewFlow, Name: "评审流程", InitialStatusID: "open", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: proofNode, InProgressStatusID: "active", CompletedStatusID: "closed",
					Nodes: []configmodel.ProjectWorkflowNode{{ID: proofNode, Name: "验证", Completion: "automatic", AutoCompleteOnDeliverables: true,
						PlanDeliverables: &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
							ID: "verification-evidence", TargetTypeID: evidenceKind, Title: "评审凭证", RequireCompletion: true,
						}}}}}}},
			{ID: evidenceFlow, Key: evidenceFlow, Name: "凭证流程", InitialStatusID: "open", Statuses: []configmodel.WorkflowStatus{statuses[0], statuses[2]},
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed"}}},
		},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{Name: "状态自动化因果验收", SpaceID: space.ID}, definition)
	must(t, err)
	credential := installStatusAutomationApp(t, world, admin, project)
	const transitionRule, downstreamRule = "complete-evidence", "follow-review"
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, transitionRule, automationmodel.AutomationRuleInput{
		Name: "自动关闭已生成凭证", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: evidenceKind},
		Action:  automationmodel.AutomationAction{Kind: "transition_status", WorkflowID: evidenceFlow, FromStatusID: "open", ToStatusID: "closed"},
	})
	must(t, err)
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, downstreamRule, automationmodel.AutomationRuleInput{
		Name: "独立完成评审后建立后续事项", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.node_completed", TypeID: reviewKind, WorkflowID: reviewFlow, NodeID: proofNode},
		Action:  automationmodel.AutomationAction{Kind: "create_record", TypeID: reviewKind, Title: "后续评审"},
	})
	must(t, err)
	source, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: reviewKind, Title: "需凭证验证的评审"}, "")
	must(t, err)
	plan, err := world.Planning.RecordPlan(ctx, planningmodel.Actor{Subject: actorSubject(admin)}, project.ID, source.ID)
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
	drainAutomation(t, ctx, world)
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, source.ID)
	must(t, err)
	if node := requireNodeState(t, flow, proofNode, "completed"); flow.Status != "closed" || len(node.ConfirmedMemberIDs) != 0 {
		t.Fatalf("completing the generated proof did not finish its source with zero votes: %+v", flow)
	}
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, transitionRule, automationmodel.RecordPageQuery{})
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
	downstream, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, downstreamRule, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(downstream.Items) != 0 {
		t.Fatalf("system-derived event re-entered automation: %+v", downstream.Items)
	}
	_, err = world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, downstreamRule, automationmodel.AutomationPreviewInput{EventID: eventID})
	requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
}

func TestAutomationConditionsAllOperatorsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "条件操作符验收")
	must(t, err)
	statuses := []configmodel.WorkflowStatus{
		{ID: "open", Name: "待处理", Category: "todo"},
		{ID: "review", Name: "待复核", Category: "in_progress"},
		{ID: "closed", Name: "已关闭", Category: "done"},
	}
	definition := configmodel.ProjectDefinition{
		Revision: 1,
		Roles:    []configmodel.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Fields: []configmodel.ProjectField{
			{ID: "summary", Key: "summary", Name: "摘要", Kind: "text"},
			{ID: "points", Key: "points", Name: "点数", Kind: "number"},
			{ID: "progress", Key: "progress", Name: "进度", Kind: "percentage"},
			{ID: "urgent", Key: "urgent", Name: "紧急", Kind: "boolean"},
			{ID: "target", Key: "target", Name: "目标日期", Kind: "date"},
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{{ID: "low", Label: "低"}, {ID: "high", Label: "高"}, {ID: "crit", Label: "紧急"}}},
			{ID: "labels", Key: "labels", Name: "分类", Kind: "multi_select", Options: []configmodel.Option{{ID: "api", Label: "API"}, {ID: "ui", Label: "UI"}}},
			{ID: "tags", Key: "tags", Name: "标签", Kind: "tags"},
			{ID: "owner", Key: "owner", Name: "责任人", Kind: "member"},
			{ID: "reviewers", Key: "reviewers", Name: "复核人", Kind: "multi_member"},
			{ID: "hidden", Key: "hidden", Name: "隐藏字段", Kind: "text"},
			{ID: "marker", Key: "marker", Name: "标记", Kind: "text"},
		},
		Types: []configmodel.ProjectWorkItemType{{
			ID: "story", Key: "story", Name: "事项", WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow", RoleIDs: []string{"lead"},
			FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "summary"}, {FieldID: "points"}, {FieldID: "progress"}, {FieldID: "urgent"},
				{FieldID: "target"}, {FieldID: "priority"}, {FieldID: "labels"}, {FieldID: "tags"},
				{FieldID: "owner"}, {FieldID: "reviewers"}, {FieldID: "marker"},
				{FieldID: "hidden", ReadRoleIDs: []string{"lead"}},
			},
		}},
		Workflows: []configmodel.ProjectWorkflow{{
			ID: "flow", Key: "flow", Name: "默认流", InitialStatusID: "open", Statuses: statuses,
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "review"}, {From: "review", To: "closed"}},
		}},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{Name: "条件操作符项目", SpaceID: space.ID}, definition)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, assignee.MemberID, "editor")
	must(t, err)
	credential := installStatusAutomationApp(t, world, admin, project)
	trigger := automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "story"}
	markAction := automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"hit"`)}}

	// Invalid operands, oversized texts, and restricted/removed fields must be rejected.
	longText := make([]byte, automationmodel.MaxAutomationConditionTextRunes+1)
	for i := range longText {
		longText[i] = 'a'
	}
	for _, bad := range []automationmodel.AutomationCondition{
		{FieldID: "priority", Operator: "any_of", Value: json.RawMessage(`["unknown"]`)},
		{FieldID: "points", Operator: "gt", Value: json.RawMessage(`"5"`)},
		{FieldID: "target", Operator: "lt", Value: json.RawMessage(`"2026-02-30"`)},
		{FieldID: "summary", Operator: "contains", Value: json.RawMessage(`"` + string(longText) + `"`)},
		{FieldID: "hidden", Operator: "is_set"},
		{FieldID: "removed", Operator: "is_empty"},
	} {
		_, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "bad-cond", automationmodel.AutomationRuleInput{
			Name: "非法条件", InstallationID: credential.Installation.ID, Enabled: true, Trigger: trigger,
			Conditions: []automationmodel.AutomationCondition{bad}, Action: markAction,
		})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	}

	matchingItem, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "story", Title: "命中事项", AssigneeIDs: []string{assignee.MemberID},
		Schedule: &workitemmodel.Schedule{StartDate: "2026-05-01", DueDate: "2026-05-20"},
		Values: map[string]json.RawMessage{
			"summary":   json.RawMessage(`"Database 100% _Timeout_ \\a.*b Alert"`),
			"points":    json.RawMessage(`12`),
			"progress":  json.RawMessage(`45`),
			"urgent":    json.RawMessage(`true`),
			"target":    json.RawMessage(`"2026-05-15"`),
			"priority":  json.RawMessage(`"high"`),
			"labels":    json.RawMessage(`["api"]`),
			"tags":      json.RawMessage(`["p0","backend"]`),
			"owner":     json.RawMessage(`"` + assignee.MemberID + `"`),
			"reviewers": json.RawMessage(`["` + admin.MemberID + `"]`),
		},
	}, "")
	must(t, err)
	nonMatchingItem, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "story", Title: "未命中事项",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-30"},
		Values: map[string]json.RawMessage{
			"summary":   json.RawMessage(`"Routine cleanup"`),
			"points":    json.RawMessage(`2`),
			"progress":  json.RawMessage(`95`),
			"urgent":    json.RawMessage(`false`),
			"target":    json.RawMessage(`"2026-06-20"`),
			"priority":  json.RawMessage(`"low"`),
			"labels":    json.RawMessage(`["ui"]`),
			"tags":      json.RawMessage(`["docs"]`),
			"reviewers": json.RawMessage(`["` + assignee.MemberID + `"]`),
			"marker":    json.RawMessage(`"already"`),
		},
	}, "")
	must(t, err)
	missEvent := statusAutomationEventID(t, db, admin, project, nonMatchingItem, "work_item.created")
	reviewStatus := "review"
	nonMatchingItem, err = world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, nonMatchingItem.ID, workitemtx.UpdateRecordTxInput{
		Revision: nonMatchingItem.Revision, Status: &reviewStatus,
	})
	must(t, err)
	matchEvent := statusAutomationEventID(t, db, admin, project, matchingItem, "work_item.created")

	for i, tc := range []struct {
		name           string
		match          string
		conditions     []automationmodel.AutomationCondition
		expectSentinel bool
		skipMiss       bool
	}{
		{"legacy equals", "all", []automationmodel.AutomationCondition{{FieldID: "priority", Equals: json.RawMessage(`"high"`)}}, false, false},
		{"not_equals", "all", []automationmodel.AutomationCondition{{FieldID: "priority", Operator: "ne", Value: json.RawMessage(`"low"`)}}, true, false},
		{"any_of select", "all", []automationmodel.AutomationCondition{{FieldID: "priority", Operator: "any_of", Value: json.RawMessage(`["high","crit"]`)}}, true, false},
		{"none_of multi_select", "all", []automationmodel.AutomationCondition{{FieldID: "labels", Operator: "none_of", Value: json.RawMessage(`["ui"]`)}}, true, false},
		{"any_of tags", "all", []automationmodel.AutomationCondition{{FieldID: "tags", Operator: "any_of", Value: json.RawMessage(`["p0"]`)}}, true, false},
		{"any_of member", "all", []automationmodel.AutomationCondition{{FieldID: "owner", Operator: "any_of", Value: json.RawMessage(`["` + assignee.MemberID + `"]`)}}, true, false},
		{"none_of multi_member", "all", []automationmodel.AutomationCondition{{FieldID: "reviewers", Operator: "none_of", Value: json.RawMessage(`["` + assignee.MemberID + `"]`)}}, true, false},
		{"greater number", "all", []automationmodel.AutomationCondition{{FieldID: "points", Operator: "gt", Value: json.RawMessage(`10`)}}, true, false},
		{"less percentage", "all", []automationmodel.AutomationCondition{{FieldID: "progress", Operator: "lt", Value: json.RawMessage(`50`)}}, true, false},
		{"less date", "all", []automationmodel.AutomationCondition{{FieldID: "target", Operator: "lt", Value: json.RawMessage(`"2026-06-01"`)}}, true, false},
		{"greater date", "all", []automationmodel.AutomationCondition{{FieldID: "target", Operator: "gt", Value: json.RawMessage(`"2026-05-01"`)}}, true, true},
		{"contains text special", "all", []automationmodel.AutomationCondition{{FieldID: "summary", Operator: "contains", Value: json.RawMessage(`"100% _timeout_ \\a.*b"`)}}, true, false},
		{"is_empty", "all", []automationmodel.AutomationCondition{{FieldID: "marker", Operator: "is_empty"}}, true, false},
		{"is_set", "all", []automationmodel.AutomationCondition{{FieldID: "owner", Operator: "is_set"}}, true, false},
		{"property status equals", "all", []automationmodel.AutomationCondition{{Property: "status", Operator: "eq", Value: json.RawMessage(`"open"`)}}, true, false},
		{"property type equals", "all", []automationmodel.AutomationCondition{{Property: "type", Operator: "eq", Value: json.RawMessage(`"story"`)}}, true, true},
		{"property assignee any_of", "all", []automationmodel.AutomationCondition{{Property: "assignee", Operator: "any_of", Value: json.RawMessage(`["` + assignee.MemberID + `"]`)}}, true, false},
		{"property due_date less", "all", []automationmodel.AutomationCondition{{Property: "due_date", Operator: "lt", Value: json.RawMessage(`"2026-06-01"`)}}, true, false},
		{"conditionMatch any", "any", []automationmodel.AutomationCondition{
			{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"crit"`)},
			{FieldID: "points", Operator: "gt", Value: json.RawMessage(`10`)},
		}, true, false},
		{"conditionMatch any legacy equals", "any", []automationmodel.AutomationCondition{
			{FieldID: "priority", Equals: json.RawMessage(`"high"`)},
		}, true, false},
		{"conditionMatch any empty", "any", nil, true, true},
	} {
		ruleID := "cond-op-" + string(rune('a'+i))
		_, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationRuleInput{
			Name: tc.name, InstallationID: credential.Installation.ID, Enabled: true,
			Trigger: trigger, ConditionMatch: tc.match, Conditions: tc.conditions, Actions: []automationmodel.AutomationAction{markAction},
		})
		must(t, err)
		var storedKind string
		must(t, db.QueryRowContext(ctx, `SELECT action->>'kind' FROM automation_rule_revisions
			WHERE (tenant_id, project_id, rule_id, revision) = ($1, $2, $3, 1)`,
			admin.TenantID, project.ID, ruleID).Scan(&storedKind))
		wantKind := "set_fields"
		if tc.expectSentinel {
			wantKind = "multi_step"
		}
		if storedKind != wantKind {
			t.Fatalf("%s stored legacy action kind=%q, want %q", tc.name, storedKind, wantKind)
		}
		hit, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: matchEvent})
		must(t, err)
		if hit.Status != "would_apply" {
			t.Fatalf("%s did not match matching item: %+v", tc.name, hit)
		}
		if tc.skipMiss {
			continue
		}
		miss, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: missEvent})
		must(t, err)
		if miss.Status != "skipped" || miss.ReasonCode != "conditions_not_met" {
			t.Fatalf("%s unexpectedly matched non-matching item: %+v", tc.name, miss)
		}
	}

	// Verify filtersql parity on unset/NULL values: ne does NOT match unset, none_of DOES match unset.
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "unset-ne", automationmodel.AutomationRuleInput{
		Name: "空值不等于", InstallationID: credential.Installation.ID, Enabled: true, Trigger: trigger,
		Conditions: []automationmodel.AutomationCondition{{FieldID: "marker", Operator: "ne", Value: json.RawMessage(`"other"`)}},
		Actions:    []automationmodel.AutomationAction{markAction},
	})
	must(t, err)
	unsetNE, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, "unset-ne", automationmodel.AutomationPreviewInput{EventID: matchEvent})
	must(t, err)
	if unsetNE.Status != "skipped" || unsetNE.ReasonCode != "conditions_not_met" {
		t.Fatalf("ne unexpectedly matched unset field: %+v", unsetNE)
	}
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "unset-none-of", automationmodel.AutomationRuleInput{
		Name: "空值none_of", InstallationID: credential.Installation.ID, Enabled: true, Trigger: trigger,
		Conditions: []automationmodel.AutomationCondition{{FieldID: "owner", Operator: "none_of", Value: json.RawMessage(`["` + assignee.MemberID + `"]`)}},
		Actions:    []automationmodel.AutomationAction{markAction},
	})
	must(t, err)
	unsetNoneOf, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, "unset-none-of", automationmodel.AutomationPreviewInput{EventID: missEvent})
	must(t, err)
	if unsetNoneOf.Status != "would_apply" {
		t.Fatalf("none_of did not match unset member field: %+v", unsetNoneOf)
	}
	// Verify negative match for greater date and property type none_of.
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "gt-date-miss", automationmodel.AutomationRuleInput{
		Name: "日期大于未命中", InstallationID: credential.Installation.ID, Enabled: true, Trigger: trigger,
		Conditions: []automationmodel.AutomationCondition{{FieldID: "target", Operator: "gt", Value: json.RawMessage(`"2026-06-01"`)}},
		Actions:    []automationmodel.AutomationAction{markAction},
	})
	must(t, err)
	gtMiss, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, "gt-date-miss", automationmodel.AutomationPreviewInput{EventID: matchEvent})
	must(t, err)
	if gtMiss.Status != "skipped" || gtMiss.ReasonCode != "conditions_not_met" {
		t.Fatalf("greater date unexpectedly matched earlier date: %+v", gtMiss)
	}
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "type-none-of", automationmodel.AutomationRuleInput{
		Name: "类型排除", InstallationID: credential.Installation.ID, Enabled: true, Trigger: trigger,
		Conditions: []automationmodel.AutomationCondition{{Property: "type", Operator: "none_of", Value: json.RawMessage(`["story"]`)}},
		Actions:    []automationmodel.AutomationAction{markAction},
	})
	must(t, err)
	typeMiss, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, "type-none-of", automationmodel.AutomationPreviewInput{EventID: matchEvent})
	must(t, err)
	if typeMiss.Status != "skipped" || typeMiss.ReasonCode != "conditions_not_met" {
		t.Fatalf("type none_of unexpectedly matched story: %+v", typeMiss)
	}

	// Simulate a pre-migration stored rule row (actions IS NULL, old equals JSON) and verify read + execution.
	const legacyRuleID = "legacy-stored-rule"
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, legacyRuleID, automationmodel.AutomationRuleInput{
		Name: "旧规则行", InstallationID: credential.Installation.ID, Enabled: true, Trigger: trigger,
		Conditions: []automationmodel.AutomationCondition{{FieldID: "priority", Equals: json.RawMessage(`"high"`)}}, Action: markAction,
	})
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE automation_rule_revisions SET actions = NULL
		WHERE (tenant_id, project_id, rule_id) = ($1, $2, $3)`, admin.TenantID, project.ID, legacyRuleID)
	must(t, err)
	loaded, err := world.Automation.GetAutomationRule(ctx, automationActor(admin), project.ID, legacyRuleID)
	must(t, err)
	if loaded.ConditionMatch != "all" || loaded.Action.Kind != "set_fields" || len(loaded.Actions) != 1 || loaded.Actions[0].Kind != "set_fields" {
		t.Fatalf("legacy stored rule did not hydrate cleanly: %+v", loaded)
	}
	legacyRecord, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "story", Title: "旧规则触发事项", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"high"`)},
	}, "")
	must(t, err)
	drainAutomation(t, ctx, world)
	afterLegacy, err := world.WorkItems.Record(ctx, workItemActor(admin), project.ID, legacyRecord.ID)
	must(t, err)
	if string(afterLegacy.Values["marker"]) != `"hit"` {
		t.Fatalf("legacy stored rule did not execute: %+v", afterLegacy.Values)
	}
}

func TestAutomationMultiStepExecutionAndRollbackOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "多步骤自动化验收")
	must(t, err)
	statuses := []configmodel.WorkflowStatus{
		{ID: "open", Name: "待处理", Category: "todo"},
		{ID: "closed", Name: "已关闭", Category: "done"},
	}
	definition := configmodel.ProjectDefinition{
		Revision: 1,
		Roles:    []configmodel.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Fields: []configmodel.ProjectField{
			{ID: "note", Key: "note", Name: "关闭说明", Kind: "text"},
			{ID: "tag", Key: "tag", Name: "处理标记", Kind: "text"},
			{ID: "secret", Key: "secret", Name: "受限审批", Kind: "text"},
		},
		Forms: []configmodel.ProjectForm{{
			ID: "close-form", Key: "close-form", Name: "关闭表单", TypeID: "story", Context: "transition",
			Fields: []configmodel.ProjectFormField{{FieldID: "note", Required: true}},
		}},
		Types: []configmodel.ProjectWorkItemType{
			{ID: "story", Key: "story", Name: "事项", WorkflowIDs: []string{"flow", "guarded"}, DefaultWorkflowID: "flow", RoleIDs: []string{"lead"},
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "note"}, {FieldID: "tag"},
					{FieldID: "secret", ReadRoleIDs: []string{"lead"}},
				}},
			{ID: "followup", Key: "followup", Name: "跟进", WorkflowIDs: []string{"plain"}, DefaultWorkflowID: "plain"},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "flow", Key: "flow", Name: "带表单流转", InitialStatusID: "open", Statuses: statuses,
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed", FormID: "close-form"}}},
			{ID: "guarded", Key: "guarded", Name: "受限流", InitialStatusID: "open", Statuses: statuses,
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed"}}},
			{ID: "plain", Key: "plain", Name: "普通流", InitialStatusID: "open", Statuses: statuses,
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed"}}},
		},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{Name: "多步骤项目", SpaceID: space.ID}, definition)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, assignee.MemberID, "editor")
	must(t, err)
	credential := installStatusAutomationApp(t, world, admin, project)

	channelID, err := uuid.NewV7()
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO notification_channels
		(tenant_id,space_id,id,name,kind,endpoint_host,endpoint_ciphertext,webhook_signing_seed,
			enabled,created_by_member_id,updated_by_member_id)
		VALUES ($1,$2,$3,'多步通知渠道','webhook','example.org',$4,$5,true,$6,$6)`,
		admin.TenantID, space.ID, channelID, make([]byte, 29), make([]byte, 32), admin.MemberID)
	must(t, err)

	read := func(id string) workitemmodel.Record {
		t.Helper()
		row, err := world.WorkItems.Record(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		return row
	}
	strPtr := func(s string) *string { return &s }

	// 1. Dependent 3-step chain: set required transition field -> transition_status -> set_dates.
	const chainRuleID = "chain-three-steps"
	chainRule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, chainRuleID, automationmodel.AutomationRuleInput{
		Name: "三步依赖链", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger:    automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "story"},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "tag", Equals: json.RawMessage(`"chain"`)}},
		Actions: []automationmodel.AutomationAction{
			{Kind: "set_fields", Values: map[string]json.RawMessage{"note": json.RawMessage(`"自动补齐说明"`)}},
			{Kind: "transition_status", WorkflowID: "flow", FromStatusID: "open", ToStatusID: "closed"},
			{Kind: "set_dates", StartDate: strPtr("today"), DueDate: strPtr("today+14")},
		},
	})
	must(t, err)
	if !chainRule.Action.IsZero() || len(chainRule.Actions) != 3 {
		t.Fatalf("multi-step rule should expose actions and zero legacy action: %+v", chainRule)
	}
	// Legacy client sending singular action must not silently drop steps of a multi-step rule.
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, chainRuleID, automationmodel.AutomationRuleInput{
		ExpectedRevision: chainRule.Revision, Name: "旧客户端回写", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "story"},
		Action:  automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"tag": json.RawMessage(`"single"`)}},
	})
	requireDomainError(t, err, http.StatusConflict, "automation_multi_step_requires_actions")

	chainItem, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "story", Title: "三步流转事项", Values: map[string]json.RawMessage{"tag": json.RawMessage(`"chain"`)},
	}, "")
	must(t, err)
	chainEvent := statusAutomationEventID(t, db, admin, project, chainItem, "work_item.created")
	chainPreview, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, chainRuleID, automationmodel.AutomationPreviewInput{EventID: chainEvent})
	must(t, err)
	if chainPreview.Status != "would_apply" || chainPreview.ActionKind != "set_fields" || len(chainPreview.Steps) != 3 ||
		chainPreview.Steps[0].Status != "would_apply" || chainPreview.Steps[1].Status != "would_apply" || chainPreview.Steps[2].Status != "would_apply" {
		t.Fatalf("preview did not carry earlier step field into required transition form: %+v", chainPreview)
	}
	drainAutomation(t, ctx, world)
	afterChain := read(chainItem.ID)
	var today, inTwoWeeks string
	must(t, db.QueryRow(`SELECT to_char(day, 'YYYY-MM-DD'), to_char(day + 14, 'YYYY-MM-DD') FROM (
		SELECT (now() AT TIME ZONE s.base_time_zone)::date AS day FROM projects p
		JOIN spaces s ON (s.tenant_id, s.id) = (p.tenant_id, p.space_id) WHERE p.id = $1) d`, project.ID).Scan(&today, &inTwoWeeks))
	if afterChain.Status != "closed" || string(afterChain.Values["note"]) != `"自动补齐说明"` ||
		afterChain.Schedule == nil || afterChain.Schedule.StartDate != today || afterChain.Schedule.DueDate != inTwoWeeks ||
		afterChain.Revision != chainItem.Revision+3 {
		t.Fatalf("3-step chain did not apply all mutations in order: %+v", afterChain)
	}
	chainRuns, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, chainRuleID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(chainRuns.Items) != 1 || chainRuns.Items[0].Status != "succeeded" || len(chainRuns.Items[0].Steps) != 3 {
		t.Fatalf("unexpected chain run receipts: %+v", chainRuns.Items)
	}
	// Retry/re-run worker after commit must not repeat steps.
	worked, err := world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if worked || read(chainItem.ID).Revision != afterChain.Revision {
		t.Fatalf("re-running worker after completion repeated work: worked=%v rev=%d", worked, read(chainItem.ID).Revision)
	}

	// 2. Failing final step rolls back created item, field mutation, events, inbox notification, and channel delivery atomically.
	const rollbackRuleID = "rollback-on-failure"
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, rollbackRuleID, automationmodel.AutomationRuleInput{
		Name: "失败整体回滚", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger:    automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "story"},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "tag", Equals: json.RawMessage(`"rollback"`)}},
		Actions: []automationmodel.AutomationAction{
			{Kind: "create_record", TypeID: "followup", Title: "不应创建的跟进"},
			{Kind: "set_fields", Values: map[string]json.RawMessage{"note": json.RawMessage(`"不应保留"`)}},
			{Kind: "send_notification", Recipients: []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}},
				NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "不应入箱"}},
			{Kind: "send_channel_message", ChannelID: channelID.String(),
				NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "不应入队"}},
			{Kind: "set_dates", DueDate: strPtr("2026-05-01")},
		},
	})
	must(t, err)
	rollbackItem, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "story", Title: "排期冲突回滚", AssigneeIDs: []string{assignee.MemberID},
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-10"},
		Values:   map[string]json.RawMessage{"tag": json.RawMessage(`"rollback"`)},
	}, "")
	must(t, err)
	drainAutomation(t, ctx, world)
	afterRollback := read(rollbackItem.ID)
	if afterRollback.Revision != rollbackItem.Revision || afterRollback.Values["note"] != nil {
		t.Fatalf("failed step left record mutation behind: %+v", afterRollback)
	}
	var rolledBackFollowups int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id,project_id,type_id)=($1,$2,'followup')`,
		admin.TenantID, project.ID).Scan(&rolledBackFollowups))
	if rolledBackFollowups != 0 {
		t.Fatalf("failed step left %d created records behind", rolledBackFollowups)
	}
	inbox, err := world.Notifications.MemberNotifications(ctx, actorSubject(assignee), notificationfixture.MemberNotificationQuery{Kind: "automation_work_item"})
	must(t, err)
	if len(inbox.Items) != 0 {
		t.Fatalf("failed step left inbox notifications behind: %+v", inbox.Items)
	}
	var channelRows int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM notification_channel_deliveries WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&channelRows))
	if channelRows != 0 {
		t.Fatalf("failed step left %d channel deliveries behind", channelRows)
	}
	rbRuns, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, rollbackRuleID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(rbRuns.Items) != 1 || rbRuns.Items[0].Status != "failed" || rbRuns.Items[0].ReasonCode != "invalid_schedule_range" ||
		len(rbRuns.Items[0].Steps) != 5 || rbRuns.Items[0].Steps[0].Status != "skipped" || rbRuns.Items[0].Steps[4].Status != "failed" ||
		rbRuns.Items[0].Steps[4].ReasonCode != "invalid_schedule_range" {
		t.Fatalf("failed run did not report the failing step cleanly: %+v", rbRuns.Items)
	}
	var leakedEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2) AND actor_automation_run_id=$3`,
		admin.TenantID, project.ID, rbRuns.Items[0].ID).Scan(&leakedEvents))
	if leakedEvents != 0 {
		t.Fatalf("failed step left %d audit events behind", leakedEvents)
	}

	// 3. create_record followed by set_fields on source + loop protection + causation depth once per run + channel receipt on step.
	const createAndEditID = "create-then-edit"
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, createAndEditID, automationmodel.AutomationRuleInput{
		Name: "新建后更新源事项", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger:    automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: "story"},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "tag", Equals: json.RawMessage(`"spawn"`)}},
		Actions: []automationmodel.AutomationAction{
			{Kind: "create_record", TypeID: "followup", Title: "自动跟进"},
			{Kind: "set_fields", Values: map[string]json.RawMessage{"note": json.RawMessage(`"已建立跟进"`)}},
			{Kind: "send_channel_message", ChannelID: channelID.String(), NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "已触发"}},
		},
	})
	must(t, err)
	spawnItem, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "story", Title: "源事项",
	}, "")
	must(t, err)
	spawnItem, err = world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, spawnItem.ID, workitemtx.UpdateRecordTxInput{
		Revision: spawnItem.Revision, Values: map[string]json.RawMessage{"tag": json.RawMessage(`"spawn"`)},
	})
	must(t, err)
	drainAutomation(t, ctx, world)
	afterSpawn := read(spawnItem.ID)
	if string(afterSpawn.Values["note"]) != `"已建立跟进"` {
		t.Fatalf("step 2 did not mutate source item after create_record: %+v", afterSpawn.Values)
	}
	spawnRuns, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, createAndEditID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(spawnRuns.Items) != 1 || spawnRuns.Items[0].Status != "succeeded" ||
		spawnRuns.Items[0].ResultRecordID == "" || spawnRuns.Items[0].ResultRecordID == spawnItem.ID ||
		len(spawnRuns.Items[0].Steps) != 3 || spawnRuns.Items[0].Steps[0].ResultRecordID != spawnRuns.Items[0].ResultRecordID ||
		spawnRuns.Items[0].Steps[1].ResultRecordID != spawnItem.ID || spawnRuns.Items[0].Steps[2].ChannelDelivery == nil {
		t.Fatalf("unexpected create_record + set_fields run receipt (or loop re-entered): %+v", spawnRuns.Items)
	}
	createdFollowup := read(spawnRuns.Items[0].ResultRecordID)
	if createdFollowup.TypeID != "followup" {
		t.Fatalf("run resultRecordId was not the created item: %+v", createdFollowup)
	}
	var auditCount, distinctRuns int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(DISTINCT actor_automation_run_id) FROM audit_events
		WHERE (tenant_id, project_id) = ($1, $2) AND actor_automation_run_id = $3`,
		admin.TenantID, project.ID, spawnRuns.Items[0].ID).Scan(&auditCount, &distinctRuns))
	if auditCount < 2 || distinctRuns != 1 {
		t.Fatalf("multi-step run did not share one causation run id across steps: count=%d distinct=%d", auditCount, distinctRuns)
	}

	// Verify run list with both legacy (steps IS NULL) and new runs without relying on ordering.
	_, err = db.ExecContext(ctx, `INSERT INTO automation_runs
		(tenant_id, project_id, id, rule_id, rule_revision, trigger_position, status, source_record_id, scheduled_for)
		VALUES ($1, $2, 'legacy-run-no-steps', $3, 1, 1, 'succeeded', $4, TIMESTAMPTZ '2026-01-01T00:00:00Z')`,
		admin.TenantID, project.ID, createAndEditID, spawnItem.ID)
	must(t, err)
	mixedRuns, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, createAndEditID, automationmodel.RecordPageQuery{})
	must(t, err)
	stepsByID := make(map[string]int, len(mixedRuns.Items))
	for _, run := range mixedRuns.Items {
		stepsByID[run.ID] = len(run.Steps)
	}
	if len(mixedRuns.Items) != 2 || stepsByID[spawnRuns.Items[0].ID] != 3 || stepsByID["legacy-run-no-steps"] != 0 {
		t.Fatalf("run list did not distinguish runs with and without stored steps: %+v", mixedRuns.Items)
	}

	// 4. Hidden required transition field cannot be satisfied by a value the installation may not read.
	const hiddenTransitionRuleID = "hidden-transition-form"
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, hiddenTransitionRuleID, automationmodel.AutomationRuleInput{
		Name: "受限表单流转", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger:    automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "story"},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "tag", Equals: json.RawMessage(`"secret-check"`)}},
		Actions: []automationmodel.AutomationAction{
			{Kind: "transition_status", WorkflowID: "guarded", FromStatusID: "open", ToStatusID: "closed"},
		},
	})
	must(t, err)
	nextDef := readAutomationProjectDefinition(t, world, admin, project.ID)
	nextDef.Forms = append(nextDef.Forms, configmodel.ProjectForm{
		ID: "secret-form", Key: "secret-form", Name: "受限关闭表单", TypeID: "story", Context: "transition",
		Fields: []configmodel.ProjectFormField{{FieldID: "secret", Required: true}},
	})
	for i := range nextDef.Workflows {
		if nextDef.Workflows[i].ID == "guarded" {
			nextDef.Workflows[i].Transitions[0].FormID = "secret-form"
		}
	}
	publishAutomationProjectDefinition(t, world, admin, project.ID, nextDef)
	secretItem, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "story", WorkflowID: "guarded", Title: "含受限审批值",
		Values: map[string]json.RawMessage{
			"tag":    json.RawMessage(`"secret-check"`),
			"secret": json.RawMessage(`"已审批"`),
		},
	}, "")
	must(t, err)
	secretEvent := statusAutomationEventID(t, db, admin, project, secretItem, "work_item.created")
	secretPreview, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, hiddenTransitionRuleID, automationmodel.AutomationPreviewInput{EventID: secretEvent})
	must(t, err)
	if secretPreview.Status != "failed" || secretPreview.ReasonCode != "transition_required_field" {
		t.Fatalf("preview relied on unreadable required transition field: %+v", secretPreview)
	}
	drainAutomation(t, ctx, world)
	if afterSecret := read(secretItem.ID); afterSecret.Status != "open" {
		t.Fatalf("execution transitioned using unreadable required field: %+v", afterSecret)
	}

	// 5. Reduced installation grant blocks execution and preview.
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	reducedItem, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "story", Title: "降权后事项", Values: map[string]json.RawMessage{"tag": json.RawMessage(`"chain"`)},
	}, "")
	must(t, err)
	reducedEvent := statusAutomationEventID(t, db, admin, project, reducedItem, "work_item.created")
	_, err = world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, chainRuleID, automationmodel.AutomationPreviewInput{EventID: reducedEvent})
	requireDomainError(t, err, http.StatusForbidden, "automation_authority_unavailable")
	drainAutomation(t, ctx, world)
	if afterReduced := read(reducedItem.ID); afterReduced.Revision != reducedItem.Revision || afterReduced.Status != "open" {
		t.Fatalf("rule executed after installation grant was reduced to viewer: %+v", afterReduced)
	}
}
