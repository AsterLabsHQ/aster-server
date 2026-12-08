package store_test

import (
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
)

func TestDeliverableNodeAutomationCausationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "自动化事件来源")
	must(t, err)

	const (
		reviewType = "review"
		reviewFlow = "review-flow"
		firstNode  = "verify"
		secondNode = "handoff"
	)
	statuses := []store.WorkflowStatus{
		{ID: "pending", Name: "待开始", Category: "todo"},
		{ID: "working", Name: "处理中", Category: "in_progress"},
		{ID: "accepted", Name: "完成", Category: "done"},
	}
	automaticNode := func(id, name string) store.ProjectWorkflowNode {
		return store.ProjectWorkflowNode{ID: id, Name: name, Completion: "automatic", AutoCompleteOnDeliverables: true,
			PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{
				{ID: id + "-evidence", TargetTypeID: "artifact", Title: name + "交付件", RequireCompletion: true},
			}}}
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: reviewType, Key: reviewType, Name: "评审", WorkflowIDs: []string{reviewFlow}, DefaultWorkflowID: reviewFlow},
			{ID: "artifact", Key: "artifact", Name: "交付件", WorkflowIDs: []string{"artifact-flow"}, DefaultWorkflowID: "artifact-flow"},
		},
		Workflows: []store.ProjectWorkflow{
			{ID: reviewFlow, Key: reviewFlow, Name: "自动评审", InitialStatusID: "pending", Statuses: statuses,
				NodeFlow: &store.ProjectNodeFlow{StartNodeID: firstNode, InProgressStatusID: "working", CompletedStatusID: "accepted",
					Nodes: []store.ProjectWorkflowNode{automaticNode(firstNode, "验证"), automaticNode(secondNode, "交接")},
					Edges: []store.ProjectNodeEdge{{From: firstNode, To: secondNode}}}},
			{ID: "artifact-flow", Key: "artifact-flow", Name: "即刻交付", InitialStatusID: "accepted", Statuses: statuses[2:]},
		},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "自动化事件项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	installation := installLinkTestApplication(t, repo, admin, project, "事件执行身份", "editor",
		[]string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	const ruleID = "one-generation"
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, store.AutomationRuleInput{
		Name: "完成验证后新建评审", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.node_completed", TypeID: reviewType, WorkflowID: reviewFlow, NodeID: firstNode},
		Action:  store.AutomationAction{Kind: "create_record", TypeID: reviewType, Title: "自动化创建的评审"},
	})
	must(t, err)

	manual, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: reviewType, Title: "成员创建的评审"}, "")
	must(t, err)
	assertCompletions := func(recordID, originRunID string) string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT audit.id, audit.details->>'nodeId', COALESCE(audit.caused_by_automation_run_id, ''),
			audit.actor_automation_run_id IS NULL, COALESCE(outbox.payload #>> '{actor,kind}', ''),
			COALESCE(outbox.customer_payload #>> '{data,completionTrigger}', ''), COALESCE(outbox.customer_payload::text, '')
			FROM audit_events audit JOIN event_outbox outbox ON outbox.event_id = audit.id
			WHERE (audit.tenant_id,audit.project_id,audit.resource_id)=($1,$2,$3) AND audit.event_type='work_item.node_completed'
			ORDER BY outbox.position`, admin.TenantID, project.ID, recordID)
		must(t, err)
		defer rows.Close()
		wantNodes := []string{firstNode, secondNode}
		var firstEventID string
		count := 0
		for rows.Next() {
			var eventID, nodeID, origin, actor, trigger, snapshot string
			var systemActor bool
			must(t, rows.Scan(&eventID, &nodeID, &origin, &systemActor, &actor, &trigger, &snapshot))
			if count >= len(wantNodes) || nodeID != wantNodes[count] || origin != originRunID || !systemActor || actor != "system" || trigger != "deliverables" {
				t.Fatalf("unexpected completion of %s: order=%d node=%s origin=%s actor=%s trigger=%s", recordID, count, nodeID, origin, actor, trigger)
			}
			if originRunID != "" && strings.Contains(snapshot, originRunID) {
				t.Fatal("automation causation leaked into the public snapshot")
			}
			if count == 0 {
				firstEventID = eventID
			}
			count++
		}
		must(t, rows.Err())
		if count != len(wantNodes) {
			t.Fatalf("record %s has %d node completions, want %d", recordID, count, len(wantNodes))
		}
		return firstEventID
	}
	manualEvent := assertCompletions(manual.ID, "")
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: manualEvent})
	must(t, err)
	if preview.Status != "would_apply" || preview.SourceRecordID != manual.ID {
		t.Fatalf("member-caused system event is not eligible: %+v", preview)
	}

	// The member-caused verify runs the rule, and the member-caused handoff advances its cursor.
	for range 2 {
		advanced, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
		must(t, err)
		if !advanced {
			t.Fatal("automation did not process the member-caused completion")
		}
	}
	advanced, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("automation consumed its own derived node completion")
	}
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "succeeded" || runs.Items[0].SourceRecordID != manual.ID || runs.Items[0].ResultRecordID == "" {
		t.Fatalf("unexpected automation runs: %+v", runs.Items)
	}
	run := runs.Items[0]
	derivedEvent := assertCompletions(run.ResultRecordID, run.ID)
	_, err = store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: derivedEvent})
	requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
}
