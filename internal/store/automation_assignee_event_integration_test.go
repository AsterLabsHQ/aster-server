package store_test

import (
	"slices"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestAutomationNotificationOnWorkItemAssigneeChange(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	assignee := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	retained := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	removed := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工作项负责人变更")
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1, Types: []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "负责人通知", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{assignee, retained, removed} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	installation := installStatusAutomationApp(t, repo, admin, project)
	const eventType = "work_item.assignees_changed"
	rule, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "notify-new-assignee", store.AutomationRuleInput{
		Name: "通知负责人", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: eventType, TypeID: "delivery"},
		Action: store.AutomationAction{
			Kind:                 "send_notification",
			Recipients:           []store.AutomationNotificationRecipient{{Kind: "record_assignees", AddedOnly: true}},
			NotificationTemplate: &store.NotificationTemplate{Title: "请处理 {{workItem.title}}"},
		},
	})
	must(t, err)
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "初稿", AssigneeIDs: []string{retained.MemberID},
	}, "")
	must(t, err)
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, record.ID, store.UpdateRecordInput{
		Revision: record.Revision, AssigneeIDs: []string{retained.MemberID, assignee.MemberID, removed.MemberID},
	})
	must(t, err)
	eventID := statusAutomationEventID(t, db, admin, project, updated, eventType)
	var published bool
	must(t, db.QueryRowContext(ctx, `SELECT customer_visible AND customer_payload -> 'data' = '{}'::jsonb
		FROM event_outbox WHERE event_id=$1`, eventID).Scan(&published))
	if !published {
		t.Fatal("assignment changes must emit a scoped event without the assignees' identities")
	}
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, record.ID, store.UpdateRecordInput{
		Revision: updated.Revision, AssigneeIDs: []string{retained.MemberID, assignee.MemberID},
	})
	must(t, err)
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID, automationkit.AutomationPreviewInput{EventID: eventID})
	must(t, err)
	if preview.Status != "would_apply" || len(preview.RecipientResolution) != 1 ||
		!slices.Equal(preview.RecipientResolution[0].MemberIDs, []string{assignee.MemberID}) {
		t.Fatalf("assignment preview resolved recipients other than the new current assignee: %+v", preview)
	}
	drainAutomation(t, ctx, repo)
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 2 || !slices.ContainsFunc(runs.Items, func(run automationkit.AutomationRun) bool {
		return run.EventID == eventID && run.Status == "succeeded"
	}) || !slices.ContainsFunc(runs.Items, func(run automationkit.AutomationRun) bool {
		return run.EventID != eventID && run.Status == "skipped" && run.ReasonCode == "automation_notification_no_recipients"
	}) {
		t.Fatalf("assignment event did not drive the notification rule: %+v", runs.Items)
	}
	for _, member := range []store.Principal{admin, retained, removed, assignee} {
		inbox, err := notifications.MemberNotifications(ctx, openPlatformSubject(member), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		if member != assignee {
			if len(inbox.Items) != 0 {
				t.Fatalf("member without a new current assignment was notified: %+v", inbox)
			}
			continue
		}
		if !slices.ContainsFunc(inbox.Items, func(item notificationfixture.MemberNotification) bool {
			return item.RecordID == record.ID && item.Content != nil && item.Content.Title == "请处理 初稿"
		}) {
			t.Fatalf("new assignee did not receive the rendered notice: %+v", inbox)
		}
	}
}
