package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestNotificationTemplateUsesLiveFieldAndRecordPermissions(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	recipient := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "模板通知权限")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "display-evidence"})
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: "display-evidence", Key: "display-evidence", Name: "摘要", Kind: "formula",
		Formula: &configmodel.FormulaDefinition{ResultKind: "text", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "evidence"}},
	})
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, definition)
	must(t, err)
	makeNotice := func(name string, allowField bool) (definitionmodel.Project, workitemmodel.Record) {
		t.Helper()
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, recipient.MemberID, "editor")
		must(t, err)
		config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
		must(t, err)
		config.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "bug-number", Prefix: "BUG", TypeIDs: []string{"bug"}}}
		_, err = repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.ProjectContentInput{Revision: config.Revision, Modules: config.Modules, TaskTemplates: config.TaskTemplates, AutomationTemplates: config.AutomationTemplates, RecordNumberSeries: config.RecordNumberSeries})
		must(t, err)
		installation := installMetricDigestExecutor(t, repo.OpenPlatform, admin, project)
		template := &notificationmodel.NotificationTemplate{
			Title: "{{workItem.number}} {{workItem.title}}",
			Paragraphs: []string{"{{project.name}} {{workItem.type}} {{workItem.status}}", "{{rule.name}}：{{triggerActor}}",
				"验证：{{field.evidence}}"},
			Fields: []notificationmodel.NotificationTemplateField{{Label: "摘要", FieldID: "display-evidence"}},
		}
		input := automationmodel.AutomationRuleInput{Name: "提醒", Enabled: true, InstallationID: installation.Installation.ID,
			Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
			Actions: []automationmodel.AutomationAction{{Kind: "send_notification", NotificationTemplate: template,
				Recipients: []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}}}},
		}
		broken := input
		broken.Actions = []automationmodel.AutomationAction{input.Actions[0].Clone()}
		broken.Actions[0].NotificationTemplate = &notificationmodel.NotificationTemplate{Title: "{{field.unbound}}"}
		_, err = repo.Automation.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, "deliver-templated", broken)
		requireMetricSnapshotError(t, err, http.StatusBadRequest, "invalid_automation_definition")
		_, err = repo.Automation.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, "deliver-templated", input)
		must(t, err)
		recordInput := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "待确认项", AssigneeIDs: []string{recipient.MemberID},
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private-evidence"`)},
		}
		if allowField {
			recordInput.RoleAssignments = map[string][]string{"qa": {recipient.MemberID}}
		}
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, recordInput, "")
		must(t, err)
		return project, record
	}
	first, firstRecord := makeNotice("已授权项目", true)
	second, _ := makeNotice("受限项目", false)
	drainNativeNotificationAutomation(t, ctx, repo.Automation)

	var stored string
	must(t, db.QueryRowContext(ctx, `SELECT notification_template::text FROM member_automation_notifications
		WHERE (tenant_id, project_id, recipient_member_id)=($1,$2,$3)`, admin.TenantID, first.ID, recipient.MemberID).Scan(&stored))
	if !strings.Contains(stored, "{{field.evidence}}") || strings.Contains(stored, "private-evidence") {
		t.Fatalf("persisted notification contained resolved field data: %s", stored)
	}
	inbox := func() map[string]notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, recipient), notificationfixture.MemberNotificationQuery{Kind: "automation_work_item"})
		must(t, err)
		result := make(map[string]notificationfixture.MemberNotification)
		for _, item := range page.Items {
			result[item.ProjectID] = item
		}
		return result
	}
	requireValue := func(item notificationfixture.MemberNotification, project definitionmodel.Project, value string) {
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

	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), first.ID, firstRecord.ID,
		workitemtx.UpdateRecordTxInput{Revision: firstRecord.Revision, AssigneeIDs: []string{}, RoleAssignments: map[string][]string{}})
	must(t, err)
	marked, err := notifications.MarkMemberNotificationRead(ctx, identityTestSubject(t, recipient), visible[first.ID].ID, visible[first.ID].MergeCount)
	must(t, err)
	requireValue(marked, first, "***")
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), first.ID, recipient.MemberID))
	if visible := inbox(); len(visible) != 1 || visible[second.ID].ID == "" {
		t.Fatalf("project membership revocation did not hide an existing notification: %+v", visible)
	}
}
