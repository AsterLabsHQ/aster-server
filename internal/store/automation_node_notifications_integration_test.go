package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestNodeAssigneeAutomationNotificationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	nodeReviewer := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	nextLead := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	itemAssignee := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "节点负责人通知")
	must(t, err)
	configuration := batchWorkflowMigrationConfiguration()
	graph := configuration.Workflows[0].NodeFlow
	graph.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	graph.Nodes[1].AssigneeMode = store.NodeAssigneeModeRoleScope
	graph.Nodes = append(graph.Nodes, store.ProjectWorkflowNode{
		ID: "publish", Name: "受限发布", Completion: "any", RoleIDs: []string{"lead"}, Restricted: true,
	})
	graph.Edges = append(graph.Edges, store.ProjectNodeEdge{From: "review", To: "publish"})
	release := publishDefinitionFixture(t, repo, owner, space.ID, configuration)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "节点通知配置", SpaceID: space.ID}, release.Revision)
	must(t, err)
	call := func(actor store.Principal, method, path string, body, output any) {
		t.Helper()
		server := memberAPIWithConfig(t, repo, actor, api.Config{Notifications: notifications})
		var content []byte
		if body != nil {
			var err error
			content, err = json.Marshal(body)
			must(t, err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(content))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s returned %d: %s", method, path, response.Code, response.Body)
		}
		must(t, json.Unmarshal(response.Body.Bytes(), output))
	}
	for _, member := range []store.Principal{nodeReviewer, nextLead, itemAssignee} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	installation := installStatusAutomationApp(t, repo, owner, project)
	const mismatch = "automation_notification_source_node_mismatch"
	const completed = "work_item.node_completed"
	planRule := store.AutomationTrigger{EventType: "work_item.date_reached", TypeID: "delivery", WorkflowID: "delivery-flow",
		NodeIDs: []string{"review"}, Deadline: &store.AutomationDeadline{Source: "node_planned_due", LocalTime: "12:00", TimeZone: "UTC"}}
	dwellRule := store.AutomationTrigger{EventType: "work_item.dwell_elapsed", TypeID: "delivery", WorkflowID: "delivery-flow",
		NodeID: "review", Dwell: &store.AutomationDwell{Source: "node", DurationMinutes: 5}}
	completionRule := store.AutomationTrigger{EventType: completed, TypeID: "delivery", WorkflowID: "delivery-flow", NodeID: "intake"}
	makeRule := func(trigger store.AutomationTrigger, message string) store.AutomationRuleInput {
		return store.AutomationRuleInput{
			Name: message, InstallationID: installation.Installation.ID, Enabled: true, Trigger: trigger,
			Action: store.AutomationAction{Kind: "send_notification",
				Recipients:           []store.AutomationNotificationRecipient{{Kind: "trigger_node_assignees"}},
				NotificationTemplate: &store.NotificationTemplate{Title: message, Paragraphs: []string{"节点：{{node}}"}}},
		}
	}
	for _, trigger := range []store.AutomationTrigger{
		{EventType: "work_item.created", TypeID: "delivery"},
		{EventType: completed, TypeID: "delivery", WorkflowID: "delivery-flow"},
		{EventType: completed, TypeID: "delivery", WorkflowID: "delivery-flow", NodeID: "publish"},
	} {
		_, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, "unsupported", makeRule(trigger, "无效通知"))
		requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	}
	for _, rule := range []struct {
		id, message string
		trigger     store.AutomationTrigger
	}{{"dwell", "节点已停留一段时间", dwellRule}, {"completed", "受理节点已完成", completionRule}} {
		_, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, rule.id, makeRule(rule.trigger, rule.message))
		must(t, err)
	}
	planPath := "/open/v1/projects/" + project.ID + "/automation-rules/planned"
	var saved store.AutomationRule
	call(owner, http.MethodPut, planPath, makeRule(planRule, "节点即将到期"), &saved)
	if len(saved.Action.Recipients) != 1 || saved.Action.Recipients[0].Kind != "trigger_node_assignees" ||
		!slices.Equal(saved.Trigger.NodeIDs, []string{"review"}) {
		t.Fatalf("HTTP did not preserve node notification authoring: %+v", saved)
	}

	create := func(title string) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			AssigneeIDs: []string{itemAssignee.MemberID},
			RoleAssignments: map[string][]string{
				"lead": {owner.MemberID}, "qa": {nodeReviewer.MemberID, nextLead.MemberID},
			}}, "")
		must(t, err)
		_, err = setWorkItemNodeAssignees(repo, ctx, owner, project.ID, row.ID, "review", store.SetRecordNodeAssigneesInput{
			Revision: nodeAssigneeFixtureRevision(t, repo, owner, project.ID, row.ID, "review", ""), MemberIDs: []string{nodeReviewer.MemberID},
		})
		must(t, err)
		return row
	}
	read := func(id string) store.Record {
		t.Helper()
		row, err := readWorkItemRecord(repo, ctx, owner, project.ID, id)
		must(t, err)
		return row
	}
	act := func(actor store.Principal, id, nodeID, action, target string) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, actor, project.ID, id)
		must(t, err)
		node := requireNodeState(t, flow, nodeID, "active")
		input := store.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt, Action: action, TargetNodeID: target}
		if action == "return" {
			input.Reason = "重新受理"
		}
		result, err := repo.ActOnRecordNode(ctx, actor, project.ID, id, nodeID, input)
		must(t, err)
		return result
	}
	inbox := func(actor store.Principal) []notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, openPlatformSubject(actor), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		return page.Items
	}
	preview := func(ruleID string, input automationkit.AutomationPreviewInput) automationkit.AutomationPreview {
		t.Helper()
		result, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, ruleID, input)
		must(t, err)
		return result
	}
	record := create("未启动的会签也能提醒")
	now := time.Now().UTC().AddDate(0, 0, 3).Truncate(24 * time.Hour).Add(12 * time.Hour)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, owner, project.ID, record.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, owner, project.ID, record.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, owner, project.ID, record.ID), RecordPlanSettings: store.RecordPlanSettings{
			NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "review", Schedule: store.Schedule{DueDate: now.Format(time.DateOnly)}}},
		},
	})
	must(t, err)
	state, err := repo.RecordNodeFlow(ctx, owner, project.ID, record.ID)
	must(t, err)
	requireNodeState(t, state, "review", "inactive")
	var planned automationkit.AutomationPreview
	call(owner, http.MethodPost, planPath+":preview", automationkit.AutomationPreviewInput{RecordID: record.ID}, &planned)
	if planned.Status != "would_apply" || planned.SourceNodeID != "review" || planned.SourceNodeAttempt != 1 ||
		planned.ScheduledFor == nil || !planned.ScheduledFor.Equal(now) || len(inbox(nodeReviewer)) != 0 {
		t.Fatalf("unopened node preview lost exact plan or wrote a receipt: %+v", planned)
	}
	advanced, err := store.AutomationServiceForTest(repo).RunNextDeadlineAutomation(ctx, now)
	must(t, err)
	var recipientInbox notificationfixture.MemberNotificationPage
	call(nodeReviewer, http.MethodGet, "/open/v1/me/notifications", nil, &recipientInbox)
	if seen := recipientInbox.Items; !advanced || len(seen) != 1 || seen[0].RecordID != record.ID ||
		seen[0].Content == nil || seen[0].Content.Title != "节点即将到期" || seen[0].Content.Link == nil ||
		seen[0].Content.Link.NodeID != "review" || seen[0].Content.Link.NodeAttempt != 1 {
		t.Fatalf("planned node did not notify only its selected owner: %+v", seen)
	}

	act(owner, record.ID, "intake", "confirm", "")
	firstCompletion := statusAutomationEventID(t, db, owner, project, read(record.ID), completed)
	dwell := preview("dwell", automationkit.AutomationPreviewInput{RecordID: record.ID, NodeID: "review"})
	if dwell.Status != "would_apply" || dwell.ScheduledFor == nil || dwell.SourceNodeID != "review" || dwell.SourceNodeAttempt != 1 {
		t.Fatalf("active node dwell preview lost exact provenance: %+v", dwell)
	}
	advanced, err = store.AutomationServiceForTest(repo).RunNextDwellAutomation(ctx, *dwell.ScheduledFor)
	must(t, err)
	if seen := inbox(nodeReviewer); !advanced || len(seen) != 2 || !slices.ContainsFunc(seen, func(item notificationfixture.MemberNotification) bool {
		return item.RecordID == record.ID && item.Content != nil && item.Content.Title == "节点已停留一段时间"
	}) {
		t.Fatalf("node dwell did not use the scoped node assignment: %+v", seen)
	}
	act(nodeReviewer, record.ID, "review", "return", "intake")
	if stale := preview("completed", automationkit.AutomationPreviewInput{EventID: firstCompletion}); stale.Status != "skipped" || stale.ReasonCode != mismatch {
		t.Fatalf("preview did not reject returned node attempt: %+v", stale)
	}
	drainAutomation(t, ctx, repo)
	if seen := inbox(owner); len(seen) != 0 {
		t.Fatalf("returned completion sent a stale notice: %+v", seen)
	}

	act(owner, record.ID, "intake", "confirm", "")
	currentCompletion := statusAutomationEventID(t, db, owner, project, read(record.ID), completed)
	_, err = updateRecordForTest(repo, ctx, owner, project.ID, record.ID, store.UpdateRecordInput{
		Revision: read(record.ID).Revision, RoleAssignments: map[string][]string{"lead": {nextLead.MemberID}},
	})
	must(t, err)
	current := preview("completed", automationkit.AutomationPreviewInput{EventID: currentCompletion})
	if current.Status != "would_apply" || current.SourceNodeID != "intake" || current.SourceNodeAttempt != 2 || len(inbox(nextLead)) != 0 {
		t.Fatalf("current completion preview did not accept late reassignment: %+v", current)
	}
	drainAutomation(t, ctx, repo)
	drainAutomation(t, ctx, repo)
	if seen := inbox(nextLead); len(seen) != 1 || seen[0].RecordID != record.ID ||
		seen[0].Content == nil || seen[0].Content.Title != "受理节点已完成" || seen[0].Content.Link == nil ||
		seen[0].Content.Link.NodeID != "intake" || seen[0].Content.Link.NodeAttempt != 2 ||
		!slices.Equal(seen[0].Content.Paragraphs, []string{"节点：" + graph.Nodes[0].Name}) {
		t.Fatalf("current completion was not delivered once to the current node owner: %+v", seen)
	}
	if seen := inbox(itemAssignee); len(seen) != 0 {
		t.Fatalf("work-item assignee received a node-only notice: %+v", seen)
	}

	migrating := create("完成后升级流程版本")
	act(owner, migrating.ID, "intake", "confirm", "")
	oldEvent := statusAutomationEventID(t, db, owner, project, read(migrating.ID), completed)
	draft, err := definitionFixtureDraft(ctx, repo, owner, space.ID)
	must(t, err)
	draft.Workflows[0].NodeFlow.Nodes[0].Name = "新版受理"
	newRelease := publishDefinitionFixture(t, repo, owner, space.ID, draft)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	config, err = publishDefinitionFixtureToProject(ctx, repo, owner, project.ID, config.Revision, newRelease.Revision)
	must(t, err)
	migration := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: config.Revision, Records: []store.RecordWorkflowMigrationRecordInput{{
		RecordID: migrating.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, migrating.ID), TargetWorkflowID: "delivery-flow",
	}, {
		RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, record.ID), TargetWorkflowID: "delivery-flow",
	}}}
	migrationPreview, err := previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, migration)
	must(t, err)
	if !migrationPreview.CanApply {
		t.Fatalf("needed a real workflow migration to test stale provenance: %+v", migrationPreview)
	}
	_, err = applyWorkItemWorkflowMigration(repo, ctx, owner, project.ID, migration, migrationPreview.PreviewHash)
	must(t, err)
	if seen := inbox(nextLead); len(seen) != 1 || seen[0].Content == nil ||
		!slices.Equal(seen[0].Content.Paragraphs, []string{"节点：***"}) || seen[0].Content.Link == nil ||
		seen[0].Content.Link.NodeID != "" || seen[0].Content.Link.NodeAttempt != 0 {
		t.Fatalf("stale node details remained visible after workflow migration: %+v", seen)
	}
	if stale := preview("completed", automationkit.AutomationPreviewInput{EventID: oldEvent}); stale.Status != "skipped" || stale.ReasonCode != mismatch {
		t.Fatalf("carried completion incorrectly matched the old workflow attempt: %+v", stale)
	}
	drainAutomation(t, ctx, repo)
	page, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(owner), project.ID, "completed", automationkit.RecordPageQuery{})
	must(t, err)
	for _, id := range []string{firstCompletion, oldEvent} {
		if !slices.ContainsFunc(page.Items, func(run automationkit.AutomationRun) bool {
			return run.EventID == id && run.Status == "skipped" && run.ReasonCode == mismatch
		}) {
			t.Fatalf("worker did not retain stale completion evidence: %+v", page)
		}
	}
}
