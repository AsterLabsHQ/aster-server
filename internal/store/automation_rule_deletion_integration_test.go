package store_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestAutomationRuleDeletionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, channels := store.NewTestNotificationChannelStore(t, db, bytes.Repeat([]byte{5}, 32), "", func(context.Context, string) error { return nil })
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "delete-rule"}
	project := notificationMergeProject(t, repo, admin, "自动化规则删除", batchWorkflowMigrationConfiguration())
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	credential := installStatusAutomationApp(t, repo, admin, project)
	installationID := credential.Installation.ID
	notice := store.AutomationAction{Kind: "send_notification",
		Recipients:           []store.AutomationNotificationRecipient{{Kind: "members", MemberIDs: []string{editor.MemberID}}},
		NotificationTemplate: &store.NotificationTemplate{Title: "查看工作项"}}
	preset := store.AutomationTemplate{ID: "creation-notice", Name: "创建通知",
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"}, Action: notice}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.AutomationTemplates = []store.AutomationTemplate{preset}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	activation := automationkit.ActivateProjectAutomationTemplateInput{ExpectedConfigRevision: config.Revision, InstallationID: installationID}
	rule, err := store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), project.ID, preset.ID, activation)
	must(t, err)
	createIssue := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "issue", Title: title}, "")
		must(t, err)
		return record
	}
	first := createIssue("删除前已执行")
	drainAutomation(t, ctx, repo)
	_ = createIssue("删除前尚未执行")

	requireDomainError(t, store.AutomationServiceForTest(repo).DeleteAutomationRule(ctx, store.AutomationActorForTest(editor), project.ID, rule.ID, rule.Revision), http.StatusForbidden, "project_admin_required")
	application := store.Principal{TenantID: admin.TenantID, InstallationID: installationID}
	requireDomainError(t, store.AutomationServiceForTest(repo).DeleteAutomationRule(ctx, store.AutomationActorForTest(application), project.ID, rule.ID, rule.Revision), http.StatusForbidden, "application_operation_forbidden")
	requireDomainError(t, store.AutomationServiceForTest(repo).DeleteAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID, rule.Revision+1), http.StatusConflict, "stale_revision")

	server := memberAPI(t, repo, admin)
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

	_, err = store.AutomationServiceForTest(repo).GetAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID)
	requireDomainError(t, err, http.StatusNotFound, "automation_rule_not_found")
	_, err = store.AutomationServiceForTest(repo).PauseAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID, rule.Revision)
	requireDomainError(t, err, http.StatusNotFound, "automation_rule_not_found")
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID, store.AutomationRuleInput{
		Name: rule.Name, InstallationID: installationID, Enabled: true, Trigger: rule.Trigger, Action: rule.Action,
	})
	requireDomainError(t, err, http.StatusConflict, "automation_rule_deleted")
	historic, err := store.AutomationServiceForTest(repo).GetAutomationRuleRevision(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID, rule.Revision)
	must(t, err)
	if historic.ID != rule.ID || !historic.Enabled || historic.Revision != rule.Revision {
		t.Fatalf("deleted rule lost its original revision: %+v", historic)
	}
	rules, err := store.AutomationServiceForTest(repo).ListAutomationRules(ctx, store.AutomationActorForTest(admin), project.ID)
	must(t, err)
	catalog, err := store.AutomationServiceForTest(repo).ListProjectAutomationTemplates(ctx, store.AutomationActorForTest(admin), project.ID)
	must(t, err)
	if len(rules) != 0 || len(catalog.Items) != 1 || catalog.Items[0].Rule != nil {
		t.Fatalf("deleted rule is still present in the live configuration: %+v %+v", rules, catalog.Items)
	}
	_ = createIssue("删除之后")
	worked, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
	must(t, err)
	if worked {
		t.Fatal("deleted event-triggered rule processed queued work")
	}
	history, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].SourceRecordID != first.ID || history.Items[0].Status != "succeeded" {
		t.Fatalf("rule deletion did not retain its only completed run: %+v", history)
	}
	inbox, err := channels.MemberNotifications(ctx, openPlatformSubject(editor), notificationfixture.MemberNotificationQuery{ProjectID: project.ID, Kind: "automation_work_item"})
	must(t, err)
	if len(inbox.Items) != 1 || inbox.Items[0].RecordID != first.ID || inbox.Items[0].SourceRule == nil || inbox.Items[0].SourceRule.ID != rule.ID {
		t.Fatalf("deleted rule lost the previously delivered notification: %+v", inbox)
	}

	var auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
		AND event_type='automation.rule_deleted' AND payload#>>'{resource,id}'=$3 AND NOT customer_visible AND customer_payload IS NULL`,
		admin.TenantID, project.ID, rule.ID).Scan(&auditCount))
	audit, err := definitionServiceForTest(repo).ProjectConfigurationAudit(ctx, definitionActorForTest(admin), project.ID, definitionfixture.ProjectConfigurationAuditQuery{EventType: "automation.rule_deleted"})
	must(t, err)
	if auditCount != 1 || len(audit.Items) != 1 || audit.Items[0].Resource.ID != rule.ID || audit.Items[0].Actor.MemberID != admin.MemberID {
		t.Fatalf("expected one private deletion event with the acting member and rule: %+v", audit)
	}
	detail, err := definitionServiceForTest(repo).ProjectConfigurationAuditEvent(ctx, definitionActorForTest(admin), project.ID, audit.Items[0].ID)
	must(t, err)
	if detail.Details["revision"] != rule.Revision || detail.Details["enabled"] != false {
		t.Fatalf("unexpected deletion audit detail: %+v", detail)
	}

	newRule, err := store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), project.ID, preset.ID, activation)
	must(t, err)
	if !newRule.Enabled || newRule.ID == rule.ID || newRule.Revision != 1 {
		t.Fatalf("template was not activated as a new rule: %+v", newRule)
	}
	newIssue := createIssue("重新激活之后")
	drainAutomation(t, ctx, repo)
	newHistory, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, newRule.ID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(newHistory.Items) != 1 || newHistory.Items[0].SourceRecordID != newIssue.ID || newHistory.Items[0].Status != "succeeded" {
		t.Fatalf("reactivated rule replayed older events or missed its first event: %+v", newHistory)
	}

	slot := time.Now().UTC().AddDate(0, 0, 2).Truncate(24 * time.Hour).Add(8 * time.Hour)
	collection, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "collection-before-delete", store.AutomationRuleInput{
		Name: "定时提醒", InstallationID: installationID, Enabled: true, Action: notice,
		Trigger: store.AutomationTrigger{EventType: "automation.collection_scheduled", TypeID: "issue",
			Collection: &store.AutomationCollectionSchedule{
				Frequency: "day", Every: 1, StartDate: slot.Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC",
				Filters: []store.AutomationCollectionFilter{{Kind: "status", Operator: "not_in", WorkflowID: "issue-flow", StatusIDs: []string{"closed"}}},
			}},
	})
	must(t, err)
	worked, err = store.AutomationServiceForTest(repo).RunNextAutomationCollection(ctx, slot)
	must(t, err)
	if !worked {
		t.Fatal("fixture did not open the scheduled batch")
	}
	opened, err := store.AutomationServiceForTest(repo).ListAutomationCollectionBatches(ctx, store.AutomationActorForTest(admin), project.ID, collection.ID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(opened.Items) != 1 || opened.Items[0].Status != "running" {
		t.Fatalf("fixture did not retain an open batch before deleting the rule: %+v", opened)
	}
	must(t, store.AutomationServiceForTest(repo).DeleteAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, collection.ID, collection.Revision))
	batches, err := store.AutomationServiceForTest(repo).ListAutomationCollectionBatches(ctx, store.AutomationActorForTest(admin), project.ID, collection.ID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(batches.Items) != 1 || batches.Items[0].ID != opened.Items[0].ID || batches.Items[0].Status != "canceled" || batches.Items[0].FinishedAt == nil {
		t.Fatalf("deleted rule did not retain a canceled open batch receipt: %+v", batches)
	}
	worked, err = store.AutomationServiceForTest(repo).RunNextAutomationCollection(ctx, slot.AddDate(0, 0, 1))
	must(t, err)
	if worked {
		t.Fatal("deleted rule can still open or advance a collection batch")
	}

	channel, err := channels.CreateSpaceNotificationChannel(ctx, openPlatformSubject(admin), admin.RequestID, project.SpaceID, notificationfixture.CreateNotificationChannelInput{
		Name: "待发送通知", Kind: "webhook", EndpointURL: "https://notifications.example/receiver",
	})
	must(t, err)
	external, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "channel-before-delete", store.AutomationRuleInput{
		Name: "外部通知", InstallationID: installationID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"},
		Action:  store.AutomationAction{Kind: "send_channel_message", ChannelID: channel.Channel.ID, NotificationTemplate: notice.NotificationTemplate},
	})
	must(t, err)
	externalIssue := createIssue("通知排队后删除规则")
	drainAutomation(t, ctx, repo)
	must(t, store.AutomationServiceForTest(repo).DeleteAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, external.ID, external.Revision))
	externalHistory, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, external.ID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(externalHistory.Items) != 1 || externalHistory.Items[0].SourceRecordID != externalIssue.ID {
		t.Fatalf("deleted rule lost external run history: %+v", externalHistory)
	}
	if delivery := externalHistory.Items[0].ChannelDelivery; delivery == nil || delivery.Status != "canceled" || delivery.FailureReason != "rule_deleted" {
		t.Fatalf("deleted rule's channel delivery was not canceled: %+v", delivery)
	}
	worked, err = channels.RunNextNotificationChannelDelivery(ctx, deliveryChannelTestSender(func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		t.Fatal("worker tried to send a delivery for a deleted rule")
		return openplatformfixture.WebhookDeliveryResult{}
	}))
	must(t, err)
	if worked {
		t.Fatal("canceled channel delivery was still due")
	}
}
