package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

type channelContentSender func(notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult

func (send channelContentSender) SendNotificationChannel(_ context.Context, _, _ string, _ []byte, _ string,
	content notificationfixture.NotificationContent,
) openplatformfixture.WebhookDeliveryResult {
	return send(content)
}

func TestNotificationChannelRendersOnlyLiveProjectPublicValues(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	const urlTemplate = "https://workspace.example.test/projects/{projectId}/items/{workItemId}"
	repo, channels := store.NewTestNotificationChannelStore(t, db, bytes.Repeat([]byte{3}, 32), urlTemplate, func(context.Context, string) error { return nil })
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "外发通知空间")
	must(t, err)
	channel, err := channels.CreateSpaceNotificationChannel(ctx, openPlatformSubject(admin), admin.RequestID, space.ID, notificationfixture.CreateNotificationChannelInput{
		Name: "提醒", Kind: "webhook", EndpointURL: "https://receiver.example.test/hook",
	})
	must(t, err)

	definition := batchWorkflowMigrationConfiguration()
	definition.Workflows[0].NodeFlow.Nodes[0].Restricted = true
	for _, field := range []store.ProjectField{
		{ID: "public-summary", Key: "public-summary", Name: "公开摘要", Kind: "text"},
		{ID: "internal-person", Key: "internal-person", Name: "联系人", Kind: "member"},
		{ID: "internal-url", Key: "internal-url", Name: "内部链接", Kind: "url"},
		{ID: "derived-evidence", Key: "derived-evidence", Name: "验证摘要", Kind: "formula",
			Formula: &store.FormulaDefinition{ResultKind: "text", Expression: store.FormulaExpression{Op: "field", FieldID: "evidence"}}},
	} {
		definition.Fields = append(definition.Fields, field)
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: field.ID})
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "外发通知项目", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	installation := installStatusAutomationApp(t, repo, admin, project)
	template := &store.NotificationTemplate{
		Title:      "{{workItem.title}} {{triggerActor}}",
		Paragraphs: []string{"节点 {{node}}", "摘要 {{field.public-summary}}", "验证 {{field.evidence}}"},
		Fields: []store.NotificationTemplateField{
			{Label: "联系人", FieldID: "internal-person"}, {Label: "内部链接", FieldID: "internal-url"},
			{Label: "验证摘要", FieldID: "derived-evidence"},
		},
	}
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "notify-channel", store.AutomationRuleInput{
		Name: "外发通知", Enabled: true, InstallationID: installation.Installation.ID,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
		Action:  store.AutomationAction{Kind: "send_channel_message", ChannelID: channel.Channel.ID, NotificationTemplate: template},
	})
	must(t, err)
	actor, err := json.Marshal(admin.MemberID)
	must(t, err)
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "待交付",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
		Values: map[string]json.RawMessage{"public-summary": json.RawMessage(`"项目可见"`),
			"evidence": json.RawMessage(`"受限验证"`), "internal-person": actor,
			"internal-url": json.RawMessage(`"https://private.example.test/internal"`)},
	}, "")
	must(t, err)
	drainAutomation(t, ctx, repo)

	// Permission changes made after enqueue must govern the outward projection.
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['lead']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'delivery','evidence')`, admin.TenantID, project.ID)
	must(t, err)
	var deliveries []notificationfixture.NotificationContent
	processed, err := channels.RunNextNotificationChannelDelivery(ctx, channelContentSender(func(item notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		deliveries = append(deliveries, item)
		return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusNoContent}
	}))
	must(t, err)
	if !processed || len(deliveries) != 1 {
		t.Fatalf("expected one authorized outbound send, got %+v", deliveries)
	}
	content := deliveries[0]
	public, err := json.Marshal(content)
	must(t, err)
	var payload map[string]json.RawMessage
	must(t, json.Unmarshal(public, &payload))
	_, hasActions := payload["actions"]
	wantFields := []notificationfixture.NotificationContentField{
		{Label: "联系人", Value: "***"}, {Label: "内部链接", Value: "***"}, {Label: "验证摘要", Value: "***"},
	}
	wantLink := notificationfixture.NotificationLink{
		ProjectID: project.ID, WorkItemID: item.ID,
		URL: "https://workspace.example.test/projects/" + project.ID + "/items/" + item.ID,
	}
	if content.Title != "待交付 ***" || !slices.Equal(content.Paragraphs, []string{"节点 ***", "摘要 项目可见", "验证 ***"}) ||
		!slices.Equal(content.Fields, wantFields) || content.Link == nil || *content.Link != wantLink || hasActions {
		t.Fatalf("incorrect outward message: %+v link=%+v", content, content.Link)
	}
}
