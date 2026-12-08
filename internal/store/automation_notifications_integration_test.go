package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestAutomationNotificationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	lin := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	zhou := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	chen := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	foreign := permissionGroupFixture(t, db, repo, admin)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "自动化通知")
	must(t, err)
	definitions := store.ProjectDefinition{Revision: 1, Types: []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definitions)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "通知规则", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{lin, zhou, chen} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	installation := installStatusAutomationApp(t, repo, admin, project)
	const ruleID, eventType = "deliver-inbox", "work_item.created"
	const noticeMessage = "请核对交付材料。"
	input := store.AutomationRuleInput{Name: "通知负责人", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: eventType, TypeID: "delivery"},
		Action: store.AutomationAction{Kind: "send_notification",
			Recipients:           []store.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &store.NotificationTemplate{Title: "  " + noticeMessage + "  "}},
	}
	incompatible := input
	incompatible.Action.Title = "cannot-mix-action-fields"
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, incompatible)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	rule, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, input)
	must(t, err)
	if rule.Action.NotificationTemplate == nil || rule.Action.NotificationTemplate.Title != noticeMessage ||
		len(rule.Action.Recipients) != 1 || rule.Action.Recipients[0].Kind != "record_assignees" {
		t.Fatalf("rule failed to persist the notification action: %+v", rule.Action)
	}

	inbox := func(actor store.Principal) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, openPlatformSubject(actor), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		return page
	}
	assertEmpty := func(actor store.Principal) {
		t.Helper()
		page := inbox(actor)
		if len(page.Items) != 0 || page.UnreadCount != 0 {
			t.Fatalf("recipient %s saw unintended notifications: %+v", actor.MemberID, page)
		}
	}
	create := func(title string, members ...string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title, AssigneeIDs: members}, "")
		must(t, err)
		return record
	}
	source := create("confidential-source-title", lin.MemberID)
	sourceEvent := statusAutomationEventID(t, db, admin, project, source, eventType)
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, source.ID,
		store.UpdateRecordInput{Revision: source.Revision, AssigneeIDs: []string{zhou.MemberID, chen.MemberID}})
	must(t, err)
	withoutRecipients := create("暂未分配负责人")
	noRecipientEvent := statusAutomationEventID(t, db, admin, project, withoutRecipients, eventType)
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: sourceEvent})
	must(t, err)
	if preview.Status != "would_apply" || preview.SourceRecordID != source.ID {
		t.Fatalf("preview disagreed with current eligible recipient set: %+v", preview)
	}
	noRecipientPreview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: noRecipientEvent})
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
	if _, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx); err == nil {
		t.Fatal("failed inbox write unexpectedly acknowledged the worker event")
	}
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 0 {
		t.Fatalf("failed notification write committed a run receipt: %+v", runs.Items)
	}
	assertEmpty(zhou)
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_test_automation_notification`)
	must(t, err)
	concurrent := make(chan error, 3)
	for range cap(concurrent) {
		go func() {
			_, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
			concurrent <- err
		}()
	}
	for range cap(concurrent) {
		must(t, <-concurrent)
	}
	drainAutomation(t, ctx, repo)
	drainAutomation(t, ctx, repo)
	runs, err = store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 2 || !slices.ContainsFunc(runs.Items, func(run automationkit.AutomationRun) bool {
		return run.SourceRecordID == source.ID && run.Status == "succeeded" && run.ResultRecordID == ""
	}) || !slices.ContainsFunc(runs.Items, func(run automationkit.AutomationRun) bool {
		return run.SourceRecordID == withoutRecipients.ID && run.Status == "skipped" && run.ReasonCode == "automation_notification_no_recipients"
	}) {
		t.Fatalf("worker did not persist success and skip in parity with preview: %+v", runs.Items)
	}
	var afterEvents int
	must(t, db.QueryRowContext(ctx, eventCountSQL, admin.TenantID, project.ID).Scan(&afterEvents))
	actual, err := readWorkItemRecord(repo, ctx, admin, project.ID, source.ID)
	must(t, err)
	if afterEvents != beforeEvents || actual.Revision != updated.Revision {
		t.Fatalf("notification mutated its source or emitted a project event: events %d→%d, item %d→%d", beforeEvents, afterEvents, updated.Revision, actual.Revision)
	}
	for _, actor := range []store.Principal{lin, foreign, admin} {
		assertEmpty(actor)
	}
	var notificationID string
	for _, actor := range []store.Principal{zhou, chen} {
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
			notificationID = notification.ID
		}
	}

	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{Name: "交付通知模板", ProjectID: project.ID})
	must(t, err)
	captured, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(admin), template.ID, template.Revision)
	must(t, err)
	presets := captured.Configuration.AutomationTemplates
	if len(presets) != 1 || presets[0].ID != ruleID || presets[0].Action.NotificationTemplate == nil ||
		presets[0].Action.NotificationTemplate.Title != noticeMessage || len(presets[0].Action.Recipients) != 1 ||
		presets[0].Action.Recipients[0].Kind != "record_assignees" {
		t.Fatalf("template capture lost the portable notification action: %+v", presets)
	}
	parts := []string{"automationTemplates"}
	reused, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "重新采用通知模板", SpaceID: template.SpaceID, TemplateID: template.ID, TemplateRevision: template.Revision, TemplateParts: &parts,
	})
	must(t, err)
	reusedConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), reused.ID)
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, reused.ID, "editor")
	must(t, err)
	activated, err := store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), reused.ID, ruleID,
		automationkit.ActivateProjectAutomationTemplateInput{ExpectedConfigRevision: reusedConfig.Revision, InstallationID: installation.Installation.ID})
	must(t, err)
	if len(activated.Action.Recipients) != 1 || activated.Action.Recipients[0].Kind != "record_assignees" ||
		activated.Action.NotificationTemplate == nil || activated.Action.NotificationTemplate.Title != noticeMessage {
		t.Fatalf("applying the template lost its notification semantics: %+v", activated.Action)
	}

	blockedRecord := create("应用撤权前的未处理事件", zhou.MemberID)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, project.ID))
	drainAutomation(t, ctx, repo)
	if page := inbox(zhou); len(page.Items) != 1 {
		t.Fatalf("revoked automation delivered another notification: %+v", page)
	}
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "交付信息读取组", MemberIDs: []string{chen.MemberID},
	})
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types[0].ReadGroupIDs = []string{group.ID}
	restricted := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	currentConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, currentConfig.Revision, restricted.Revision)
	must(t, err)
	assertEmpty(zhou)
	marked, err := notifications.MarkAllMemberNotificationsRead(ctx, openPlatformSubject(zhou), "")
	must(t, err)
	if marked != 0 {
		t.Fatalf("batch read bypassed the active work-item permission group: %d", marked)
	}
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{chen.MemberID, zhou.MemberID},
	})
	must(t, err)
	if restored := inbox(zhou); len(restored.Items) != 1 || restored.UnreadCount != 1 {
		t.Fatalf("hidden receipt was changed or lost during permission adjustment: %+v", restored)
	}
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, source.ID,
		store.UpdateRecordInput{Revision: actual.Revision, AssigneeIDs: []string{chen.MemberID}})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, blockedRecord.ID,
		store.UpdateRecordInput{Revision: blockedRecord.Revision, AssigneeIDs: []string{}})
	must(t, err)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, zhou.MemberID))
	assertEmpty(zhou)
	_, err = notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(zhou), notificationID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = readWorkItemRecord(repo, ctx, admin, project.ID, source.ID)
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, source.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, source.ID), true)
	must(t, err)
	assertEmpty(chen)
}

func TestDeadlineAutomationNotificationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	recipient := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "排期通知")
	must(t, err)
	configuration := store.ProjectDefinition{Revision: 1, Types: []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, configuration)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "临期自动提醒", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, recipient.MemberID, "editor")
	must(t, err)
	installation := installStatusAutomationApp(t, repo, admin, project)
	const ruleID = "deadline-notice"
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, store.AutomationRuleInput{
		Name: "到期提醒", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{TypeID: "delivery", EventType: "work_item.date_reached",
			Deadline: &store.AutomationDeadline{Source: "planned_due_date", LocalTime: "12:00", TimeZone: "UTC"}},
		Action: store.AutomationAction{Kind: "send_notification",
			Recipients:           []store.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &store.NotificationTemplate{Title: "今天到期，请确认。"}},
	})
	must(t, err)
	when := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour).Add(12 * time.Hour)
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "有明确排期的交付项", AssigneeIDs: []string{recipient.MemberID},
		Schedule: &store.Schedule{DueDate: when.Format(time.DateOnly)},
	}, "")
	must(t, err)
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{RecordID: record.ID})
	must(t, err)
	if preview.Status != "would_apply" || preview.ScheduledFor == nil || !preview.ScheduledFor.Equal(when) {
		t.Fatalf("deadline notification preview changed scheduling semantics: %+v", preview)
	}
	advanced, err := store.AutomationServiceForTest(repo).RunNextDeadlineAutomation(ctx, when.Add(-time.Second))
	must(t, err)
	if advanced {
		t.Fatal("deadline notification ran before its scheduled time")
	}
	advanced, err = store.AutomationServiceForTest(repo).RunNextDeadlineAutomation(ctx, when)
	must(t, err)
	page, err := notifications.MemberNotifications(ctx, openPlatformSubject(recipient), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if !advanced || len(page.Items) != 1 || page.Items[0].RecordID != record.ID || page.UnreadCount != 1 {
		t.Fatalf("scheduled rule did not produce exactly one recipient notification: %+v", page)
	}
}
