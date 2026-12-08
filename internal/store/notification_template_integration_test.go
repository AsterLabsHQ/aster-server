package store_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestNotificationTemplateUsesLiveFieldAndRecordPermissions(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	recipient := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "模板通知权限")
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "display-evidence"})
	definition.Fields = append(definition.Fields, store.ProjectField{
		ID: "display-evidence", Key: "display-evidence", Name: "摘要", Kind: "formula",
		Formula: &store.FormulaDefinition{ResultKind: "text", Expression: store.FormulaExpression{Op: "field", FieldID: "evidence"}},
	})
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	makeNotice := func(name string, allowField bool) (store.Project, store.Record) {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, recipient.MemberID, "editor")
		must(t, err)
		config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
		must(t, err)
		config.RecordNumberSeries = []store.RecordNumberSeries{{ID: "bug-number", Prefix: "BUG", TypeIDs: []string{"bug"}}}
		_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
		must(t, err)
		installation := installStatusAutomationApp(t, repo, admin, project)
		template := &store.NotificationTemplate{
			Title: "{{workItem.number}} {{workItem.title}}",
			Paragraphs: []string{"{{project.name}} {{workItem.type}} {{workItem.status}}", "{{rule.name}}：{{triggerActor}}",
				"验证：{{field.evidence}}"},
			Fields: []store.NotificationTemplateField{{Label: "摘要", FieldID: "display-evidence"}},
		}
		input := store.AutomationRuleInput{Name: "提醒", Enabled: true, InstallationID: installation.Installation.ID,
			Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
			Action: store.AutomationAction{Kind: "send_notification", NotificationTemplate: template,
				Recipients: []store.AutomationNotificationRecipient{{Kind: "record_assignees"}}},
		}
		broken := input
		broken.Action.NotificationTemplate = &store.NotificationTemplate{Title: "{{field.unbound}}"}
		_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "deliver-templated", broken)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
		_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "deliver-templated", input)
		must(t, err)
		recordInput := store.CreateRecordInput{TypeID: "bug", Title: "待确认项", AssigneeIDs: []string{recipient.MemberID},
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private-evidence"`)},
		}
		if allowField {
			recordInput.RoleAssignments = map[string][]string{"qa": {recipient.MemberID}}
		}
		record, err := createRecordForTest(repo, ctx, admin, project.ID, recordInput, "")
		must(t, err)
		return project, record
	}
	first, firstRecord := makeNotice("已授权项目", true)
	second, _ := makeNotice("受限项目", false)
	drainAutomation(t, ctx, repo)

	var stored string
	must(t, db.QueryRowContext(ctx, `SELECT notification_template::text FROM member_automation_notifications
		WHERE (tenant_id, project_id, recipient_member_id)=($1,$2,$3)`, admin.TenantID, first.ID, recipient.MemberID).Scan(&stored))
	if !strings.Contains(stored, "{{field.evidence}}") || strings.Contains(stored, "private-evidence") {
		t.Fatalf("persisted notification contained resolved field data: %s", stored)
	}
	inbox := func() map[string]notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, openPlatformSubject(recipient), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		result := make(map[string]notificationfixture.MemberNotification)
		for _, item := range page.Items {
			result[item.ProjectID] = item
		}
		return result
	}
	requireValue := func(item notificationfixture.MemberNotification, project store.Project, value string) {
		t.Helper()
		content := item.Content
		if content == nil || content.Title != "BUG-1 待确认项" || len(content.Paragraphs) != 3 || len(content.Fields) != 1 ||
			content.Paragraphs[0] != project.Name+" 缺陷 待处理" || !strings.HasPrefix(content.Paragraphs[1], "提醒：") ||
			content.Paragraphs[1] == "提醒：" || content.Paragraphs[2] != "验证："+value || content.Fields[0].Value != value ||
			content.Link == nil || content.Link.ProjectID != project.ID || content.Link.WorkItemID != item.RecordID {
			t.Fatalf("incorrect content for %s: %+v", project.Name, content)
		}
	}
	visible := inbox()
	if len(visible) != 2 {
		t.Fatalf("expected both projects' notifications: %+v", visible)
	}
	requireValue(visible[first.ID], first, "private-evidence")
	requireValue(visible[second.ID], second, "***")

	_, err = updateRecordForTest(repo, ctx, admin, first.ID, firstRecord.ID,
		store.UpdateRecordInput{Revision: firstRecord.Revision, AssigneeIDs: []string{}, RoleAssignments: map[string][]string{}})
	must(t, err)
	marked, err := notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(recipient), visible[first.ID].ID)
	must(t, err)
	requireValue(marked, first, "***")
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), first.ID, recipient.MemberID))
	if visible := inbox(); len(visible) != 1 || visible[second.ID].ID == "" {
		t.Fatalf("project membership revocation did not hide an existing notification: %+v", visible)
	}
}
