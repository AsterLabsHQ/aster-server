package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

type channelContentSender func(notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult

func (send channelContentSender) SendNotificationChannel(_ context.Context, _, _ string, _ []byte, _ string,
	content notificationfixture.NotificationContent,
) openplatformfixture.WebhookDeliveryResult {
	return send(content)
}

func TestNotificationChannelRendersOnlyLiveProjectPublicValues(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	const urlTemplate = "https://workspace.example.test/projects/{projectId}/items/{workItemId}"
	repo := projectfixture.New(db)
	channels := metricDigestTestChannels(t, db, 3, urlTemplate, repo.WorkItems.Pipeline())
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "外发通知空间")
	must(t, err)
	channel, err := channels.CreateSpaceNotificationChannel(ctx, identityTestSubject(t, admin), admin.RequestID, space.ID, notificationfixture.CreateNotificationChannelInput{
		Name: "提醒", Kind: "webhook", EndpointURL: "https://receiver.example.test/hook",
	})
	must(t, err)

	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Workflows[0].NodeFlow.Nodes[0].Restricted = true
	for _, field := range []configmodel.ProjectField{
		{ID: "public-summary", Key: "public-summary", Name: "公开摘要", Kind: "text"},
		{ID: "internal-person", Key: "internal-person", Name: "联系人", Kind: "member"},
		{ID: "internal-url", Key: "internal-url", Name: "内部链接", Kind: "url"},
		{ID: "derived-evidence", Key: "derived-evidence", Name: "验证摘要", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "text", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "evidence"}}},
	} {
		definition.Fields = append(definition.Fields, field)
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: field.ID})
	}
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, definition)
	must(t, err)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "外发通知项目", SpaceID: space.ID,
	}, release)
	must(t, err)
	installation := installMetricDigestExecutor(t, repo.OpenPlatform, admin, project)
	template := &notificationmodel.NotificationTemplate{
		Title:      "{{workItem.title}} {{triggerActor}}",
		Paragraphs: []string{"节点 {{node}}", "摘要 {{field.public-summary}}", "验证 {{field.evidence}}"},
		Fields: []notificationmodel.NotificationTemplateField{
			{Label: "联系人", FieldID: "internal-person"}, {Label: "内部链接", FieldID: "internal-url"},
			{Label: "验证摘要", FieldID: "derived-evidence"},
		},
	}
	_, err = repo.Automation.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, "notify-channel", automationmodel.AutomationRuleInput{
		Name: "外发通知", Enabled: true, InstallationID: installation.Installation.ID,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
		Actions: []automationmodel.AutomationAction{{Kind: "send_channel_message", ChannelID: channel.Channel.ID, NotificationTemplate: template}},
	})
	must(t, err)
	actor, err := json.Marshal(admin.MemberID)
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "待交付",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
		Values: map[string]json.RawMessage{"public-summary": json.RawMessage(`"项目可见"`),
			"evidence": json.RawMessage(`"受限验证"`), "internal-person": actor,
			"internal-url": json.RawMessage(`"https://private.example.test/internal"`)},
	}, "")
	must(t, err)
	drainNativeNotificationAutomation(t, ctx, repo.Automation)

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

func drainNativeNotificationAutomation(t *testing.T, ctx context.Context, service *automation.Service) {
	t.Helper()
	for range 32 {
		advanced, err := service.RunNextAutomation(ctx)
		must(t, err)
		if !advanced {
			return
		}
	}
	t.Fatal("notification automation queue did not drain")
}
