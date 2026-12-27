package automation_test

import (
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationNotificationOnWorkItemAssigneeChange(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	retained := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	removed := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "工作项负责人变更")
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{
		Name: "负责人通知", SpaceID: space.ID,
	}, definition)
	must(t, err)
	for _, member := range []testworld.Actor{assignee, retained, removed} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	installation := installStatusAutomationApp(t, world, admin, project)
	const eventType = "work_item.assignees_changed"
	rule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "notify-new-assignee", automationmodel.AutomationRuleInput{
		Name: "通知负责人", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: eventType, TypeID: "delivery"},
		Actions: []automationmodel.AutomationAction{{
			Kind:                 "send_notification",
			Recipients:           []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees", AddedOnly: true}},
			NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "请处理 {{workItem.title}}"},
		}},
	})
	must(t, err)
	record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "初稿", AssigneeIDs: []string{retained.MemberID},
	}, "")
	must(t, err)
	updated, err := world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{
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
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{
		Revision: updated.Revision, AssigneeIDs: []string{retained.MemberID, assignee.MemberID},
	})
	must(t, err)
	preview, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, rule.ID, automationmodel.AutomationPreviewInput{EventID: eventID})
	must(t, err)
	if preview.Status != "would_apply" || len(preview.RecipientResolution) != 1 ||
		!slices.Equal(preview.RecipientResolution[0].MemberIDs, []string{assignee.MemberID}) {
		t.Fatalf("assignment preview resolved recipients other than the new current assignee: %+v", preview)
	}
	drainAutomation(t, ctx, world)
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, rule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 2 || !slices.ContainsFunc(runs.Items, func(run automationmodel.AutomationRun) bool {
		return run.EventID == eventID && run.Status == "succeeded"
	}) || !slices.ContainsFunc(runs.Items, func(run automationmodel.AutomationRun) bool {
		return run.EventID != eventID && run.Status == "skipped" && run.ReasonCode == "automation_notification_no_recipients"
	}) {
		t.Fatalf("assignment event did not drive the notification rule: %+v", runs.Items)
	}
	for _, member := range []testworld.Actor{admin, retained, removed, assignee} {
		inbox, err := notifications.MemberNotifications(ctx, actorSubject(member), notificationfixture.MemberNotificationQuery{Kind: "automation_work_item"})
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
