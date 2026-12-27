package server_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationRuleDeletionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	channelConfig, err := notificationfixture.NewChannelConfig(bytes.Repeat([]byte{5}, 32), "")
	must(t, err)
	channelConfig = channelConfig.WithEndpointValidator(func(context.Context, string) error { return nil })
	channels := projectproviders.NewNotificationService(platformdb.NewTxManager(db), channelConfig, planning.LoadRegionalHolidayLookupTx, world.WorkItems.Pipeline())
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "delete-rule"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "自动化规则删除")
	must(t, err)
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin),
		configmodel.CreateProjectInput{Name: "自动化规则删除", SpaceID: space.ID}, projectfixture.BatchWorkflowMigrationDefinition())
	must(t, err)
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	credential := installStatusAutomationApp(t, world, admin, project)
	installationID := credential.Installation.ID
	notice := automationmodel.AutomationAction{Kind: "send_notification",
		Recipients:           []automationmodel.AutomationNotificationRecipient{{Kind: "members", MemberIDs: []string{editor.MemberID}}},
		NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "查看工作项"}}
	preset := automationmodel.AutomationTemplate{ID: "creation-notice", Name: "创建通知", ConditionMatch: "all",
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"}, Actions: []automationmodel.AutomationAction{notice}}
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	config.AutomationTemplates = []automationmodel.AutomationTemplate{preset}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.ProjectContentInput{
		Revision: config.Revision, Modules: config.Modules, TaskTemplates: config.TaskTemplates,
		AutomationTemplates: config.AutomationTemplates, RecordNumberSeries: config.RecordNumberSeries,
	})
	must(t, err)
	activation := automationmodel.ActivateProjectAutomationTemplateInput{ExpectedConfigRevision: config.Revision, InstallationID: installationID}
	rule, err := world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), project.ID, preset.ID, activation)
	must(t, err)
	createIssue := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title}, "")
		must(t, err)
		return record
	}
	first := createIssue("删除前已执行")
	drainAutomation(t, ctx, world)
	_ = createIssue("删除前尚未执行")

	requireDomainError(t, world.Automation.DeleteAutomationRule(ctx, automationActorForAPITest(t, editor), project.ID, rule.ID, rule.Revision), http.StatusForbidden, "project_admin_required")
	application := automationmodel.Actor{TenantID: admin.TenantID, InstallationID: installationID}
	requireDomainError(t, world.Automation.DeleteAutomationRule(ctx, application, project.ID, rule.ID, rule.Revision), http.StatusForbidden, "application_operation_forbidden")
	requireDomainError(t, world.Automation.DeleteAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, rule.Revision+1), http.StatusConflict, "stale_revision")

	server := memberTestHandler(t, world, admin, api.Config{})
	rulePath := "/open/v1/projects/" + project.ID + "/automation-rules/" + rule.ID
	deleteRequest := func(query, body string, status int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodDelete, rulePath+query, strings.NewReader(body))
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status || (status == http.StatusNoContent && response.Body.Len() != 0) {
			t.Fatalf("delete rule returned %d, want %d: %s", response.Code, status, response.Body)
		}
	}
	deleteRequest("?revision=1&revision=1", "", http.StatusBadRequest)
	deleteRequest("?revision=1", `{}`, http.StatusBadRequest)
	deleteRequest("?revision=1", "", http.StatusNoContent)
	deleteRequest("?revision=1", "", http.StatusNotFound)

	_, err = world.Automation.GetAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID)
	requireDomainError(t, err, http.StatusNotFound, "automation_rule_not_found")
	_, err = world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, rule.Revision)
	requireDomainError(t, err, http.StatusNotFound, "automation_rule_not_found")
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, automationmodel.AutomationRuleInput{
		Name: rule.Name, InstallationID: installationID, Enabled: true, Trigger: rule.Trigger, Actions: rule.Actions,
	})
	requireDomainError(t, err, http.StatusConflict, "automation_rule_deleted")
	historic, err := world.Automation.GetAutomationRuleRevision(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, rule.Revision)
	must(t, err)
	if historic.ID != rule.ID || !historic.Enabled || historic.Revision != rule.Revision {
		t.Fatalf("deleted rule lost its original revision: %+v", historic)
	}
	rules, err := world.Automation.ListAutomationRules(ctx, automationActorForAPITest(t, admin), project.ID)
	must(t, err)
	catalog, err := world.Automation.ListProjectAutomationTemplates(ctx, automationActorForAPITest(t, admin), project.ID)
	must(t, err)
	if len(rules) != 0 || len(catalog.Items) != 1 || catalog.Items[0].Rule != nil {
		t.Fatalf("deleted rule is still present in the live configuration: %+v %+v", rules, catalog.Items)
	}
	_ = createIssue("删除之后")
	worked, err := world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if worked {
		t.Fatal("deleted event-triggered rule processed queued work")
	}
	history, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].SourceRecordID != first.ID || history.Items[0].Status != "succeeded" {
		t.Fatalf("rule deletion did not retain its only completed run: %+v", history)
	}
	inbox, err := channels.MemberNotifications(ctx, identityTestSubject(t, editor), notificationfixture.MemberNotificationQuery{ProjectID: project.ID, Kind: "automation_work_item"})
	must(t, err)
	if len(inbox.Items) != 1 || inbox.Items[0].RecordID != first.ID || inbox.Items[0].SourceRule == nil || inbox.Items[0].SourceRule.ID != rule.ID {
		t.Fatalf("deleted rule lost the previously delivered notification: %+v", inbox)
	}

	var auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
		AND event_type='automation.rule_deleted' AND payload#>>'{resource,id}'=$3 AND NOT customer_visible AND customer_payload IS NULL`,
		admin.TenantID, project.ID, rule.ID).Scan(&auditCount))
	audit, err := world.Definition.ProjectConfigurationAudit(ctx, definitionActorForAPITest(t, admin), project.ID, definitionbiz.ProjectConfigurationAuditQuery{EventType: "automation.rule_deleted"})
	must(t, err)
	if auditCount != 1 || len(audit.Items) != 1 || audit.Items[0].Resource.ID != rule.ID || audit.Items[0].Actor.MemberID != admin.MemberID {
		t.Fatalf("expected one private deletion event with the acting member and rule: %+v", audit)
	}
	detail, err := world.Definition.ProjectConfigurationAuditEvent(ctx, definitionActorForAPITest(t, admin), project.ID, audit.Items[0].ID)
	must(t, err)
	if detail.Details["revision"] != rule.Revision || detail.Details["enabled"] != false {
		t.Fatalf("unexpected deletion audit detail: %+v", detail)
	}

	newRule, err := world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), project.ID, preset.ID, activation)
	must(t, err)
	if !newRule.Enabled || newRule.ID == rule.ID || newRule.Revision != 1 {
		t.Fatalf("template was not activated as a new rule: %+v", newRule)
	}
	newIssue := createIssue("重新激活之后")
	drainAutomation(t, ctx, world)
	newHistory, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, newRule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(newHistory.Items) != 1 || newHistory.Items[0].SourceRecordID != newIssue.ID || newHistory.Items[0].Status != "succeeded" {
		t.Fatalf("reactivated rule replayed older events or missed its first event: %+v", newHistory)
	}

	slot := time.Now().UTC().AddDate(0, 0, 2).Truncate(24 * time.Hour).Add(8 * time.Hour)
	collection, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "collection-before-delete", automationmodel.AutomationRuleInput{
		Name: "定时提醒", InstallationID: installationID, Enabled: true, Actions: []automationmodel.AutomationAction{notice},
		Trigger: automationmodel.AutomationTrigger{EventType: "automation.collection_scheduled", TypeID: "issue",
			Collection: &automationmodel.AutomationCollectionSchedule{
				Frequency: "day", Every: 1, StartDate: slot.Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC",
				Filters: []automationmodel.AutomationCollectionFilter{{Kind: "status", Operator: "not_in", WorkflowID: "issue-flow", StatusIDs: []string{"closed"}}},
			}},
	})
	must(t, err)
	worked, err = world.Automation.RunNextAutomationCollection(ctx, slot)
	must(t, err)
	if !worked {
		t.Fatal("fixture did not open the scheduled batch")
	}
	opened, err := world.Automation.ListAutomationCollectionBatches(ctx, automationActorForAPITest(t, admin), project.ID, collection.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(opened.Items) != 1 || opened.Items[0].Status != "running" {
		t.Fatalf("fixture did not retain an open batch before deleting the rule: %+v", opened)
	}
	must(t, world.Automation.DeleteAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, collection.ID, collection.Revision))
	batches, err := world.Automation.ListAutomationCollectionBatches(ctx, automationActorForAPITest(t, admin), project.ID, collection.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(batches.Items) != 1 || batches.Items[0].ID != opened.Items[0].ID || batches.Items[0].Status != "canceled" || batches.Items[0].FinishedAt == nil {
		t.Fatalf("deleted rule did not retain a canceled open batch receipt: %+v", batches)
	}
	worked, err = world.Automation.RunNextAutomationCollection(ctx, slot.AddDate(0, 0, 1))
	must(t, err)
	if worked {
		t.Fatal("deleted rule can still open or advance a collection batch")
	}

	channel, err := channels.CreateSpaceNotificationChannel(ctx, identityTestSubject(t, admin), admin.RequestID, project.SpaceID, notificationfixture.CreateNotificationChannelInput{
		Name: "待发送通知", Kind: "webhook", EndpointURL: "https://notifications.example/receiver",
	})
	must(t, err)
	external, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "channel-before-delete", automationmodel.AutomationRuleInput{
		Name: "外部通知", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"},
		Actions: []automationmodel.AutomationAction{{Kind: "send_channel_message", ChannelID: channel.Channel.ID, NotificationTemplate: notice.NotificationTemplate}},
	})
	must(t, err)
	externalIssue := createIssue("通知排队后删除规则")
	drainAutomation(t, ctx, world)
	must(t, world.Automation.DeleteAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, external.ID, external.Revision))
	externalHistory, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, external.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(externalHistory.Items) != 1 || externalHistory.Items[0].SourceRecordID != externalIssue.ID {
		t.Fatalf("deleted rule lost external run history: %+v", externalHistory)
	}
	if delivery := externalHistory.Items[0].ChannelDelivery; delivery == nil || delivery.Status != "canceled" || delivery.FailureReason != "rule_deleted" {
		t.Fatalf("deleted rule's channel delivery was not canceled: %+v", delivery)
	}
	worked, err = channels.RunNextNotificationChannelDelivery(ctx, notificationfixture.SenderFunc(func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		t.Fatal("worker tried to send a delivery for a deleted rule")
		return openplatformfixture.WebhookDeliveryResult{}
	}))
	must(t, err)
	if worked {
		t.Fatal("canceled channel delivery was still due")
	}
}
