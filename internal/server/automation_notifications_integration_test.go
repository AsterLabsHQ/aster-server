package server_test

import (
	"encoding/json"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationNotificationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	lin := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	zhou := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	chen := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	foreign := otherTenantAdmin(t, db)
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "自动化通知")
	must(t, err)
	definitions := configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "通知规则", SpaceID: space.ID}, definitions)
	must(t, err)
	for _, member := range []testworld.Actor{lin, zhou, chen} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	installation := installStatusAutomationApp(t, world, admin, project)
	const ruleID, eventType = "deliver-inbox", "work_item.created"
	const noticeMessage = "请核对交付材料。"
	input := automationmodel.AutomationRuleInput{Name: "通知负责人", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: eventType, TypeID: "delivery"},
		Actions: []automationmodel.AutomationAction{{Kind: "send_notification",
			Recipients:           []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "  " + noticeMessage + "  "}}},
	}
	incompatible := input
	incompatible.Actions = []automationmodel.AutomationAction{input.Actions[0].Clone()}
	incompatible.Actions[0].Title = "cannot-mix-action-fields"
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, incompatible)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	rule, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, input)
	must(t, err)
	if len(rule.Actions) != 1 || rule.Actions[0].NotificationTemplate == nil || rule.Actions[0].NotificationTemplate.Title != noticeMessage ||
		len(rule.Actions[0].Recipients) != 1 || rule.Actions[0].Recipients[0].Kind != "record_assignees" {
		t.Fatalf("rule failed to persist the notification action: %+v", rule.Actions)
	}

	inbox := func(actor testworld.Actor) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, actor), notificationfixture.MemberNotificationQuery{Kind: "automation_work_item"})
		must(t, err)
		return page
	}
	assertEmpty := func(actor testworld.Actor) {
		t.Helper()
		page := inbox(actor)
		if len(page.Items) != 0 || page.UnreadCount != 0 {
			t.Fatalf("recipient %s saw unintended notifications: %+v", actor.MemberID, page)
		}
	}
	create := func(title string, members ...string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title, AssigneeIDs: members}, "")
		must(t, err)
		return record
	}
	source := create("confidential-source-title", lin.MemberID)
	sourceEvent := statusAutomationEventID(t, db, admin, project, source, eventType)
	updated, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID,
		workitemtx.UpdateRecordTxInput{Revision: source.Revision, AssigneeIDs: []string{zhou.MemberID, chen.MemberID}})
	must(t, err)
	withoutRecipients := create("暂未分配负责人")
	noRecipientEvent := statusAutomationEventID(t, db, admin, project, withoutRecipients, eventType)
	preview, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: sourceEvent})
	must(t, err)
	if preview.Status != "would_apply" || preview.SourceRecordID != source.ID {
		t.Fatalf("preview disagreed with current eligible recipient set: %+v", preview)
	}
	noRecipientPreview, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: noRecipientEvent})
	must(t, err)
	if noRecipientPreview.Status != "skipped" || noRecipientPreview.ReasonCode != "automation_notification_no_recipients" {
		t.Fatalf("preview did not explain an empty recipient set: %+v", noRecipientPreview)
	}
	assertEmpty(zhou)
	assertEmpty(chen)

	var beforeEvents int
	eventCountSQL := `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`
	must(t, db.QueryRowContext(ctx, eventCountSQL, admin.TenantID, project.ID).Scan(&beforeEvents))
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications ADD CONSTRAINT reject_test_automation_notification CHECK
		(kind <> 'automation_work_item') NOT VALID`)
	must(t, err)
	if _, err := world.Automation.RunNextAutomation(ctx); err == nil {
		t.Fatal("failed inbox write unexpectedly acknowledged the worker event")
	}
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 0 {
		t.Fatalf("failed notification write committed a run receipt: %+v", runs.Items)
	}
	assertEmpty(zhou)
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_test_automation_notification`)
	must(t, err)
	advanced, err := world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("failed event retried before its backoff elapsed")
	}
	_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at = clock_timestamp() - interval '1 second'
		WHERE (queue_kind,tenant_id,scope_id)=('automation_event',$1,$2) AND attempts=1 AND blocked_at IS NULL`,
		admin.TenantID, project.ID)
	must(t, err)
	concurrent := make(chan error, 3)
	for range cap(concurrent) {
		go func() {
			_, err := world.Automation.RunNextAutomation(ctx)
			concurrent <- err
		}()
	}
	for range cap(concurrent) {
		must(t, <-concurrent)
	}
	drainAutomation(t, ctx, world)
	drainAutomation(t, ctx, world)
	runs, err = world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 2 || !slices.ContainsFunc(runs.Items, func(run automationmodel.AutomationRun) bool {
		return run.SourceRecordID == source.ID && run.Status == "succeeded" && run.ResultRecordID == ""
	}) || !slices.ContainsFunc(runs.Items, func(run automationmodel.AutomationRun) bool {
		return run.SourceRecordID == withoutRecipients.ID && run.Status == "skipped" && run.ReasonCode == "automation_notification_no_recipients"
	}) {
		t.Fatalf("worker did not persist success and skip in parity with preview: %+v", runs.Items)
	}
	var afterEvents int
	must(t, db.QueryRowContext(ctx, eventCountSQL, admin.TenantID, project.ID).Scan(&afterEvents))
	actual, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID)
	must(t, err)
	if afterEvents != beforeEvents || actual.Revision != updated.Revision {
		t.Fatalf("notification mutated its source or emitted a project event: events %d→%d, item %d→%d", beforeEvents, afterEvents, updated.Revision, actual.Revision)
	}
	for _, actor := range []testworld.Actor{lin, foreign, admin} {
		assertEmpty(actor)
	}
	var zhouSnapshot notificationfixture.MemberNotificationReadSnapshot
	for _, actor := range []testworld.Actor{zhou, chen} {
		page := inbox(actor)
		if len(page.Items) != 1 || page.UnreadCount != 1 {
			t.Fatalf("current assignee %s did not receive exactly one notification: %+v", actor.MemberID, page)
		}
		notification := page.Items[0]
		if notification.Kind != "automation_work_item" || notification.ProjectID != project.ID ||
			notification.RecordID != source.ID || notification.Content == nil || notification.Content.Title != noticeMessage || notification.Actionable ||
			notification.SourceRule == nil || notification.SourceRule.ID != rule.ID ||
			notification.SourceRule.Name != rule.Name || notification.SourceRule.Revision != rule.Revision ||
			notification.TriggerActor == nil || notification.TriggerActor.Kind != "member" || notification.TriggerActor.ID != admin.MemberID {
			t.Fatalf("invalid automation inbox projection: %+v", notification)
		}
		body, err := json.Marshal(notification)
		must(t, err)
		for _, confidential := range []string{"confidential-source-title", "requestId", "spaceId", "\"status\"", "recipientMemberId", "runId", "ruleId", installation.Installation.ID} {
			if strings.Contains(string(body), confidential) {
				t.Fatalf("notification disclosed %s: %s", confidential, body)
			}
		}
		if actor.MemberID == zhou.MemberID {
			zhouSnapshot = notificationfixture.MemberNotificationReadSnapshot{ID: notification.ID, MergeCount: notification.MergeCount}
		}
	}

	template, err := projectfixture.CaptureTemplate(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{Name: "交付通知模板", ProjectID: project.ID})
	must(t, err)
	captured, err := world.Definition.TemplateRelease(ctx, definitionActorForAPITest(t, admin), template.ID, template.Revision)
	must(t, err)
	presets := captured.Configuration.AutomationTemplates
	if len(presets) != 1 || presets[0].ID != ruleID || len(presets[0].Actions) != 1 || presets[0].Actions[0].NotificationTemplate == nil ||
		presets[0].Actions[0].NotificationTemplate.Title != noticeMessage || len(presets[0].Actions[0].Recipients) != 1 ||
		presets[0].Actions[0].Recipients[0].Kind != "record_assignees" {
		t.Fatalf("template capture lost the portable notification action: %+v", presets)
	}
	parts := []string{"automationTemplates"}
	reused, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "重新采用通知模板", SpaceID: template.SpaceID, TemplateID: template.ID, TemplateRevision: template.Revision, TemplateParts: &parts,
	})
	must(t, err)
	reusedConfig, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), reused.ID)
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, reused.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	activated, err := world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), reused.ID, ruleID,
		automationmodel.ActivateProjectAutomationTemplateInput{ExpectedConfigRevision: reusedConfig.Revision, InstallationID: installation.Installation.ID})
	must(t, err)
	if len(activated.Actions) != 1 || len(activated.Actions[0].Recipients) != 1 || activated.Actions[0].Recipients[0].Kind != "record_assignees" ||
		activated.Actions[0].NotificationTemplate == nil || activated.Actions[0].NotificationTemplate.Title != noticeMessage {
		t.Fatalf("applying the template lost its notification semantics: %+v", activated.Actions)
	}

	blockedRecord := create("应用撤权前的未处理事件", zhou.MemberID)
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID))
	drainAutomation(t, ctx, world)
	if page := inbox(zhou); len(page.Items) != 1 {
		t.Fatalf("revoked automation delivered another notification: %+v", page)
	}
	group, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "交付信息读取组", MemberIDs: []string{chen.MemberID},
	})
	must(t, err)
	currentDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft := currentDraft.Configuration
	draft.Types[0].ReadGroupIDs = []string{group.ID}
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, draft)
	must(t, err)
	assertEmpty(zhou)
	marked, err := notifications.MarkMemberNotificationsRead(ctx, identityTestSubject(t, zhou), "", []notificationfixture.MemberNotificationReadSnapshot{zhouSnapshot})
	must(t, err)
	if marked != 0 {
		t.Fatalf("batch read bypassed the active work-item permission group: %d", marked)
	}
	_, err = world.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{chen.MemberID, zhou.MemberID},
	})
	must(t, err)
	if restored := inbox(zhou); len(restored.Items) != 1 || restored.UnreadCount != 1 {
		t.Fatalf("hidden receipt was changed or lost during permission adjustment: %+v", restored)
	}
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID,
		workitemtx.UpdateRecordTxInput{Revision: actual.Revision, AssigneeIDs: []string{chen.MemberID}})
	must(t, err)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, blockedRecord.ID,
		workitemtx.UpdateRecordTxInput{Revision: blockedRecord.Revision, AssigneeIDs: []string{}})
	must(t, err)
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, zhou.MemberID))
	assertEmpty(zhou)
	_, err = notifications.MarkMemberNotificationRead(ctx, identityTestSubject(t, zhou), zhouSnapshot.ID, zhouSnapshot.MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID)
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID, lifecycleFixtureRevision(t, world, admin, project.ID, source.ID), true)
	must(t, err)
	assertEmpty(chen)
}

func TestDeadlineAutomationNotificationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	recipient := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "排期通知")
	must(t, err)
	configuration := configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "临期自动提醒", SpaceID: space.ID}, configuration)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, recipient.MemberID, "editor")
	must(t, err)
	installation := installStatusAutomationApp(t, world, admin, project)
	const ruleID = "deadline-notice"
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.AutomationRuleInput{
		Name: "到期提醒", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "delivery", EventType: "work_item.date_reached",
			Deadline: &automationmodel.AutomationDeadline{Source: "planned_due_date", LocalTime: "12:00", TimeZone: "UTC"}},
		Actions: []automationmodel.AutomationAction{{Kind: "send_notification",
			Recipients:           []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "今天到期，请确认。"}}},
	})
	must(t, err)
	when := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour).Add(12 * time.Hour)
	record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "有明确排期的交付项", AssigneeIDs: []string{recipient.MemberID},
		Schedule: &workitemmodel.Schedule{DueDate: when.Format(time.DateOnly)},
	}, "")
	must(t, err)
	preview, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{RecordID: record.ID})
	must(t, err)
	if preview.Status != "would_apply" || preview.ScheduledFor == nil || !preview.ScheduledFor.Equal(when) {
		t.Fatalf("deadline notification preview changed scheduling semantics: %+v", preview)
	}
	advanced, err := world.Automation.RunNextDeadlineAutomation(ctx, when.Add(-time.Second))
	must(t, err)
	if advanced {
		t.Fatal("deadline notification ran before its scheduled time")
	}
	advanced, err = world.Automation.RunNextDeadlineAutomation(ctx, when)
	must(t, err)
	page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, recipient), notificationfixture.MemberNotificationQuery{Kind: "automation_work_item"})
	must(t, err)
	if !advanced || len(page.Items) != 1 || page.Items[0].RecordID != record.ID || page.UnreadCount != 1 {
		t.Fatalf("scheduled rule did not produce exactly one recipient notification: %+v", page)
	}
}
