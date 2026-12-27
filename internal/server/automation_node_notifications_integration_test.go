package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestNodeAssigneeAutomationNotificationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	nodeReviewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	nextLead := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	itemAssignee := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "节点负责人通知")
	must(t, err)
	configuration := projectfixture.BatchWorkflowMigrationDefinition()
	graph := configuration.Workflows[0].NodeFlow
	graph.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	graph.Nodes[1].AssigneeMode = configengine.NodeAssigneeModeRoleScope
	graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{
		ID: "publish", Name: "受限发布", Completion: "any", RoleIDs: []string{"lead"}, Restricted: true,
	})
	graph.Edges = append(graph.Edges, configmodel.ProjectNodeEdge{From: "review", To: "publish"})
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{
		Name: "节点通知配置", SpaceID: space.ID}, configuration)
	must(t, err)
	call := func(actor testworld.Actor, method, path string, body, output any) {
		t.Helper()
		server := memberTestHandler(t, world, actor, api.Config{Notifications: notifications})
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
	for _, member := range []testworld.Actor{nodeReviewer, nextLead, itemAssignee} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	installation := installStatusAutomationApp(t, world, owner, project)
	const mismatch = "automation_notification_source_node_mismatch"
	const completed = "work_item.node_completed"
	planRule := automationmodel.AutomationTrigger{EventType: "work_item.date_reached", TypeID: "delivery", WorkflowID: "delivery-flow",
		NodeIDs: []string{"review"}, Deadline: &automationmodel.AutomationDeadline{Source: "node_planned_due", LocalTime: "12:00", TimeZone: "UTC"}}
	dwellRule := automationmodel.AutomationTrigger{EventType: "work_item.dwell_elapsed", TypeID: "delivery", WorkflowID: "delivery-flow",
		NodeIDs: []string{"review"}, Dwell: &automationmodel.AutomationDwell{Source: "node", DurationMinutes: 5}}
	completionRule := automationmodel.AutomationTrigger{EventType: completed, TypeID: "delivery", WorkflowID: "delivery-flow", NodeID: "intake"}
	makeRule := func(trigger automationmodel.AutomationTrigger, message string) automationmodel.AutomationRuleInput {
		return automationmodel.AutomationRuleInput{
			Name: message, InstallationID: installation.Installation.ID, Enabled: true, Trigger: trigger,
			Actions: []automationmodel.AutomationAction{{Kind: "send_notification",
				Recipients:           []automationmodel.AutomationNotificationRecipient{{Kind: "trigger_node_assignees"}},
				NotificationTemplate: &notificationmodel.NotificationTemplate{Title: message, Paragraphs: []string{"节点：{{node}}"}}}},
		}
	}
	for _, trigger := range []automationmodel.AutomationTrigger{
		{EventType: "work_item.created", TypeID: "delivery"},
		{EventType: completed, TypeID: "delivery", WorkflowID: "delivery-flow"},
		{EventType: completed, TypeID: "delivery", WorkflowID: "delivery-flow", NodeID: "publish"},
	} {
		_, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, owner), project.ID, "unsupported", makeRule(trigger, "无效通知"))
		requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	}
	for _, rule := range []struct {
		id, message string
		trigger     automationmodel.AutomationTrigger
	}{{"dwell", "节点已停留一段时间", dwellRule}, {"completed", "受理节点已完成", completionRule}} {
		_, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, owner), project.ID, rule.id, makeRule(rule.trigger, rule.message))
		must(t, err)
	}
	planPath := "/open/v1/projects/" + project.ID + "/automation-rules/planned"
	var saved automationmodel.AutomationRule
	call(owner, http.MethodPut, planPath, makeRule(planRule, "节点即将到期"), &saved)
	if len(saved.Actions) != 1 || len(saved.Actions[0].Recipients) != 1 || saved.Actions[0].Recipients[0].Kind != "trigger_node_assignees" ||
		!slices.Equal(saved.Trigger.NodeIDs, []string{"review"}) {
		t.Fatalf("HTTP did not preserve node notification authoring: %+v", saved)
	}

	create := func(title string) workitemmodel.Record {
		t.Helper()
		row, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			AssigneeIDs: []string{itemAssignee.MemberID},
			RoleAssignments: map[string][]string{
				"lead": {owner.MemberID}, "qa": {nodeReviewer.MemberID, nextLead.MemberID},
			}}, "")
		must(t, err)
		_, err = world.WorkItems.SetRecordNodeAssignees(ctx, workItemActorForAPITest(t, owner), project.ID, row.ID, "review", workitemmodel.SetRecordNodeAssigneesInput{
			Revision: automationNodeAssigneeRevision(t, world, owner, project.ID, row.ID, "review"), MemberIDs: []string{nodeReviewer.MemberID},
		})
		must(t, err)
		return row
	}
	read := func(id string) workitemmodel.Record {
		t.Helper()
		row, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, id)
		must(t, err)
		return row
	}
	act := func(actor testworld.Actor, id, nodeID, action, target string) workitemmodel.RecordNodeFlow {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, id)
		must(t, err)
		node := requireNodeState(t, flow, nodeID, "active")
		input := workitemmodel.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt, Action: action, TargetNodeID: target}
		if action == "return" {
			input.Reason = "重新受理"
		}
		result, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, id, nodeID, input)
		must(t, err)
		return result
	}
	inbox := func(actor testworld.Actor) []notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, actor), notificationfixture.MemberNotificationQuery{Kind: "automation_work_item"})
		must(t, err)
		return page.Items
	}
	preview := func(ruleID string, input automationmodel.AutomationPreviewInput) automationmodel.AutomationPreview {
		t.Helper()
		result, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, owner), project.ID, ruleID, input)
		must(t, err)
		return result
	}
	record := create("未启动的会签也能提醒")
	now := time.Now().UTC().AddDate(0, 0, 3).Truncate(24 * time.Hour).Add(12 * time.Hour)
	_, err = world.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, owner), project.ID, record.ID, planningmodel.UpdateRecordPlanInput{
		RecordRevision: automationPlanRootRevision(t, world, owner, project.ID, record.ID), SettingsRevision: automationPlanSettingsRevision(t, world, owner, project.ID, record.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{
			NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "review", Schedule: planningmodel.Schedule{DueDate: now.Format(time.DateOnly)}}},
		},
	})
	must(t, err)
	state, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, record.ID)
	must(t, err)
	requireNodeState(t, state, "review", "inactive")
	var planned automationmodel.AutomationPreview
	call(owner, http.MethodPost, planPath+":preview", automationmodel.AutomationPreviewInput{RecordID: record.ID}, &planned)
	if planned.Status != "would_apply" || planned.SourceNodeID != "review" || planned.SourceNodeAttempt != 1 ||
		planned.ScheduledFor == nil || !planned.ScheduledFor.Equal(now) || len(inbox(nodeReviewer)) != 0 {
		t.Fatalf("unopened node preview lost exact plan or wrote a receipt: %+v", planned)
	}
	advanced, err := world.Automation.RunNextDeadlineAutomation(ctx, now)
	must(t, err)
	var recipientInbox notificationfixture.MemberNotificationPage
	call(nodeReviewer, http.MethodGet, "/open/v1/me/notifications?kind=automation_work_item", nil, &recipientInbox)
	if seen := recipientInbox.Items; !advanced || len(seen) != 1 || seen[0].RecordID != record.ID ||
		seen[0].Content == nil || seen[0].Content.Title != "节点即将到期" || seen[0].Content.Link == nil ||
		seen[0].Content.Link.NodeID != "review" || seen[0].Content.Link.NodeAttempt != 1 {
		t.Fatalf("planned node did not notify only its selected owner: %+v", seen)
	}

	act(owner, record.ID, "intake", "confirm", "")
	firstCompletion := statusAutomationEventID(t, db, owner, project, read(record.ID), completed)
	dwell := preview("dwell", automationmodel.AutomationPreviewInput{RecordID: record.ID, NodeID: "review"})
	if dwell.Status != "would_apply" || dwell.ScheduledFor == nil || dwell.SourceNodeID != "review" || dwell.SourceNodeAttempt != 1 {
		t.Fatalf("active node dwell preview lost exact provenance: %+v", dwell)
	}
	advanced, err = world.Automation.RunNextDwellAutomation(ctx, *dwell.ScheduledFor)
	must(t, err)
	if seen := inbox(nodeReviewer); !advanced || len(seen) != 2 || !slices.ContainsFunc(seen, func(item notificationfixture.MemberNotification) bool {
		return item.RecordID == record.ID && item.Content != nil && item.Content.Title == "节点已停留一段时间"
	}) {
		t.Fatalf("node dwell did not use the scoped node assignment: %+v", seen)
	}
	act(nodeReviewer, record.ID, "review", "return", "intake")
	if stale := preview("completed", automationmodel.AutomationPreviewInput{EventID: firstCompletion}); stale.Status != "skipped" || stale.ReasonCode != mismatch {
		t.Fatalf("preview did not reject returned node attempt: %+v", stale)
	}
	drainAutomation(t, ctx, world)
	if seen := inbox(owner); len(seen) != 0 {
		t.Fatalf("returned completion sent a stale notice: %+v", seen)
	}

	act(owner, record.ID, "intake", "confirm", "")
	currentCompletion := statusAutomationEventID(t, db, owner, project, read(record.ID), completed)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, owner), project.ID, record.ID, workitemtx.UpdateRecordTxInput{
		Revision: read(record.ID).Revision, RoleAssignments: map[string][]string{"lead": {nextLead.MemberID}},
	})
	must(t, err)
	current := preview("completed", automationmodel.AutomationPreviewInput{EventID: currentCompletion})
	if current.Status != "would_apply" || current.SourceNodeID != "intake" || current.SourceNodeAttempt != 2 || len(inbox(nextLead)) != 0 {
		t.Fatalf("current completion preview did not accept late reassignment: %+v", current)
	}
	drainAutomation(t, ctx, world)
	drainAutomation(t, ctx, world)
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
	currentDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	draft := currentDraft.Configuration
	draft.Workflows[0].NodeFlow.Nodes[0].Name = "新版受理"
	config, err := publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, owner), project.ID, draft)
	must(t, err)
	migration := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: config.Revision, Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{
		RecordID: migrating.ID, ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, migrating.ID), TargetWorkflowID: "delivery-flow",
	}, {
		RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, record.ID), TargetWorkflowID: "delivery-flow",
	}}}
	migrationPreview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, migration)
	must(t, err)
	if !migrationPreview.CanApply {
		t.Fatalf("needed a real workflow migration to test stale provenance: %+v", migrationPreview)
	}
	_, err = world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, migration, migrationPreview.PreviewHash)
	must(t, err)
	if seen := inbox(nextLead); len(seen) != 1 || seen[0].Content == nil ||
		!slices.Equal(seen[0].Content.Paragraphs, []string{"节点：***"}) || seen[0].Content.Link == nil ||
		seen[0].Content.Link.NodeID != "" || seen[0].Content.Link.NodeAttempt != 0 {
		t.Fatalf("stale node details remained visible after workflow migration: %+v", seen)
	}
	if stale := preview("completed", automationmodel.AutomationPreviewInput{EventID: oldEvent}); stale.Status != "skipped" || stale.ReasonCode != mismatch {
		t.Fatalf("carried completion incorrectly matched the old workflow attempt: %+v", stale)
	}
	drainAutomation(t, ctx, world)
	page, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, owner), project.ID, "completed", automationmodel.RecordPageQuery{})
	must(t, err)
	for _, id := range []string{firstCompletion, oldEvent} {
		if !slices.ContainsFunc(page.Items, func(run automationmodel.AutomationRun) bool {
			return run.EventID == id && run.Status == "skipped" && run.ReasonCode == mismatch
		}) {
			t.Fatalf("worker did not retain stale completion evidence: %+v", page)
		}
	}
}
