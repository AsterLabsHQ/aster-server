package store_test

import (
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestAutomationNotificationOnWorkItemAssigneeChange(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	assignee := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := repo.CreateSpace(ctx, admin, "工作项负责人变更")
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1, Types: []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "负责人通知", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, assignee.MemberID, "editor")
	must(t, err)
	installation := installStatusAutomationApp(t, repo, admin, project)
	const eventType = "work_item.assignees_changed"
	rule, err := repo.PutAutomationRule(ctx, admin, project.ID, "notify-new-assignee", store.AutomationRuleInput{
		Name: "通知负责人", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: eventType, TypeID: "delivery"},
		Action: store.AutomationAction{
			Kind: "send_notification",
			Recipients: []store.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &store.NotificationTemplate{Title: "请处理 {{workItem.title}}"},
		},
	})
	must(t, err)
	record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "初稿", AssigneeIDs: []string{admin.MemberID},
	}, "")
	must(t, err)
	updated, err := repo.UpdateRecord(ctx, admin, project.ID, record.ID, store.UpdateRecordInput{
		Revision: record.Revision, AssigneeIDs: []string{admin.MemberID, assignee.MemberID},
	})
	must(t, err)
	eventID := statusAutomationEventID(t, db, admin, project, updated, eventType)
	var published bool
	must(t, db.QueryRowContext(ctx, `SELECT customer_visible AND customer_payload -> 'data' = '{}'::jsonb
		FROM event_outbox WHERE event_id=$1`, eventID).Scan(&published))
	if !published {
		t.Fatal("assignment changes must emit a scoped event without the assignees' identities")
	}
	drainAutomation(t, ctx, repo)
	runs, err := repo.ListAutomationRuns(ctx, admin, project.ID, rule.ID, store.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].EventID != eventID || runs.Items[0].Status != "succeeded" {
		t.Fatalf("assignment event did not drive the notification rule: %+v", runs.Items)
	}
	for _, member := range []store.Principal{admin, assignee} {
		inbox, err := repo.MemberNotifications(ctx, member, store.MemberNotificationQuery{})
		must(t, err)
		if member == admin {
			if len(inbox.Items) != 0 {
				t.Fatalf("triggering member was notified: %+v", inbox)
			}
			continue
		}
		if !slices.ContainsFunc(inbox.Items, func(item store.MemberNotification) bool {
			return item.RecordID == record.ID && item.Content != nil && item.Content.Title == "请处理 初稿"
		}) {
			t.Fatalf("new assignee did not receive the rendered notice: %+v", inbox)
		}
	}
}
