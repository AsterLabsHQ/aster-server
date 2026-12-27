package automation_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationChannelActionScopePreviewAndReceipts(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	// The rule worker only needs channel metadata. Delivery and secret handling
	// are exercised independently with a configured sender.
	world := projectfixture.New(db)
	channels := world.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	inside, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "同空间通知渠道")
	must(t, err)
	outside, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "另一个空间")
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{
		Name: "交付项目", SpaceID: inside.ID,
	}, definition)
	must(t, err)
	installation := installStatusAutomationApp(t, world, admin, project)
	seedChannel := func(spaceID string) string {
		t.Helper()
		id, err := uuid.NewV7()
		must(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO notification_channels
			(tenant_id,space_id,id,name,kind,endpoint_host,endpoint_ciphertext,webhook_signing_seed,
				enabled,created_by_member_id,updated_by_member_id)
			VALUES ($1,$2,$3,'交付通知','webhook','example.org',$4,$5,true,$6,$6)`,
			admin.TenantID, spaceID, id, make([]byte, 29), make([]byte, 32), admin.MemberID)
		must(t, err)
		return id.String()
	}
	homeChannel := seedChannel(inside.ID)
	otherChannel := seedChannel(outside.ID)
	projectAdmin := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(admin), inside.ID, projectAdmin.MemberID, "member")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, projectAdmin.MemberID, "admin")
	must(t, err)
	spaceAdmin := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(admin), inside.ID, spaceAdmin.MemberID, "admin")
	must(t, err)
	choices, err := channels.ListProjectNotificationChannels(ctx, actorSubject(projectAdmin), project.ID)
	must(t, err)
	if len(choices) != 1 || choices[0].ID != homeChannel {
		t.Fatalf("direct project administrator did not get precisely the home channel choices: %+v", choices)
	}
	_, err = channels.ListSpaceNotificationChannels(ctx, actorSubject(projectAdmin), inside.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	managed, err := channels.ListSpaceNotificationChannels(ctx, actorSubject(spaceAdmin), inside.ID)
	must(t, err)
	if len(managed) != 1 || managed[0].ID != homeChannel {
		t.Fatalf("space administrator did not get the current space channels: %+v", managed)
	}
	_, err = channels.ListProjectNotificationChannels(ctx, actorSubject(spaceAdmin), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = channels.GetSpaceNotificationChannel(ctx, actorSubject(spaceAdmin), inside.ID, otherChannel)
	requireDomainError(t, err, http.StatusNotFound, "notification_channel_not_found")
	input := automationmodel.AutomationRuleInput{
		Name: "通知交付频道", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
		Actions: []automationmodel.AutomationAction{{
			Kind: "send_channel_message", ChannelID: otherChannel,
			NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "新建 {{workItem.title}}"},
		}},
	}
	const ruleID = "notify-delivery-channel"
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	requireDomainError(t, err, http.StatusBadRequest, "automation_notification_channel_unavailable")
	input.Actions[0].ChannelID = homeChannel
	rule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	must(t, err)
	if len(rule.Actions) != 1 || rule.Actions[0].ChannelID != homeChannel {
		t.Fatalf("rule did not save its scoped delivery destination: %+v", rule.Actions)
	}
	template, err := projectfixture.CaptureTemplate(ctx, world.Definition, definitionActor(admin), configmodel.CreateTemplateInput{
		Name: "从通知项目另存", ProjectID: project.ID,
	})
	must(t, err)
	templateRelease, err := world.Definition.TemplateRelease(ctx, definitionActor(admin), template.ID, template.Revision)
	must(t, err)
	if slices.ContainsFunc(templateRelease.Configuration.AutomationTemplates, func(preset automationmodel.AutomationTemplate) bool {
		return preset.ID == ruleID || slices.ContainsFunc(preset.Actions, func(step automationmodel.AutomationAction) bool {
			return step.Kind == "send_channel_message"
		})
	}) {
		t.Fatal("a space-local destination became part of a portable template")
	}

	record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "演示交付"}, "")
	must(t, err)
	eventID := statusAutomationEventID(t, db, admin, project, record, "work_item.created")
	preview, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: eventID})
	must(t, err)
	if preview.Status != "would_apply" || preview.ActionKind != "send_channel_message" {
		t.Fatalf("channel rule preview did not resolve a usable destination: %+v", preview)
	}
	var enqueued int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM notification_channel_deliveries
		WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&enqueued))
	if enqueued != 0 {
		t.Fatal("preview enqueued a real channel message")
	}
	drainAutomation(t, ctx, world)
	run := func() automationmodel.AutomationRun {
		t.Helper()
		page, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].Status != "succeeded" || page.Items[0].ChannelDelivery == nil {
			t.Fatalf("automation did not expose its channel receipt: %+v", page.Items)
		}
		return page.Items[0]
	}
	delivery := run().ChannelDelivery
	if delivery.ChannelID != homeChannel || delivery.ChannelKind != "webhook" || delivery.Status != "pending" ||
		delivery.AttemptCount != 0 || delivery.NextAttemptAt == nil {
		t.Fatalf("unexpected initial delivery receipt: %+v", delivery)
	}
	must(t, channels.DeleteSpaceNotificationChannel(ctx, actorSubject(admin), admin.RequestID, inside.ID, homeChannel, 1))
	canceled := run().ChannelDelivery
	if canceled.ID != delivery.ID || canceled.Status != "canceled" || canceled.NextAttemptAt != nil || canceled.FinishedAt == nil {
		t.Fatalf("channel deletion did not cancel and retain the pending receipt: %+v", canceled)
	}
	preview, err = world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: eventID})
	must(t, err)
	if preview.Status != "failed" || preview.ReasonCode != "automation_notification_channel_unavailable" {
		t.Fatalf("deleted channel was still accepted by preview: %+v", preview)
	}
	input.ExpectedRevision, input.Enabled = rule.Revision, false
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	requireDomainError(t, err, http.StatusBadRequest, "automation_notification_channel_unavailable")
}
