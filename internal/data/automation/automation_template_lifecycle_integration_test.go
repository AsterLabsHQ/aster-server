package automation_test

import (
	"encoding/json"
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

func TestAutomationTemplateLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), "自动化模板空间")
	must(t, err)
	template, err := world.Definition.CreateTemplate(ctx, definitionActor(owner), configmodel.CreateTemplateInput{
		Name: "缺陷自动化模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definitions := projectfixture.SampleDefinition()
	definitions.Revision = 1
	presets := []automationmodel.AutomationTemplate{{
		ID: "fill-evidence", Name: "记录待验证", Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}},
		Action:     automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"待验证"`)}},
	}}
	draft, err := world.Definition.SaveTemplateDraft(ctx, definitionActor(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions, AutomationTemplates: &presets,
	})
	must(t, err)
	first, err := world.Definition.PublishTemplateDraft(ctx, definitionActor(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	if len(first.Configuration.AutomationTemplates) != 1 || first.Configuration.AutomationTemplates[0].ID != presets[0].ID {
		t.Fatalf("first template release lost its portable automation: %+v", first.Configuration.AutomationTemplates)
	}
	// Verify unchanged single-step old template keeps its exact legacy JSON shape (no actions/conditionMatch).
	legacyPresetRaw, err := json.Marshal(first.Configuration.AutomationTemplates[0])
	must(t, err)
	var legacyPresetFields map[string]json.RawMessage
	must(t, json.Unmarshal(legacyPresetRaw, &legacyPresetFields))
	if legacyPresetFields["action"] == nil || legacyPresetFields["actions"] != nil || legacyPresetFields["conditionMatch"] != nil {
		t.Fatalf("single-step template changed legacy JSON shape: %s", legacyPresetRaw)
	}

	create := configmodel.CreateProjectInput{Name: "带有待启用规则的项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision}
	preview, err := world.Definition.PreviewProjectCreation(ctx, definitionActor(owner), create)
	must(t, err)
	if !preview.CanCreate || preview.Summary.AutomationTemplates != 1 || preview.TemplateParts == nil ||
		!slices.Contains(*preview.TemplateParts, "automationTemplates") || !slices.ContainsFunc(preview.Issues, func(issue configmodel.ConfigurationIssue) bool {
		return issue.Code == "project_creation_automation_binding_pending"
	}) {
		t.Fatalf("creation preview missed the pending executor: %+v", preview)
	}
	create.PreviewHash = preview.PreviewHash
	project, err := world.Definition.CreateProject(ctx, definitionActor(owner), create)
	must(t, err)
	active, err := world.Automation.ListAutomationRules(ctx, automationActor(owner), project.ID)
	must(t, err)
	if len(active) != 0 {
		t.Fatalf("template activation bypassed the project executor grant: %+v", active)
	}
	config, err := world.Definition.Config(ctx, definitionActor(owner), project.ID)
	must(t, err)
	if len(config.AutomationTemplates) != 1 || config.AutomationTemplates[0].Name != presets[0].Name {
		t.Fatalf("creation lost the portable rule: %+v", config.AutomationTemplates)
	}
	sections := []string{"modules"}
	create.Name, create.TemplateParts, create.PreviewHash = "仅复制模块的项目", &sections, ""
	partialProject, err := world.Definition.CreateProject(ctx, definitionActor(owner), create)
	must(t, err)
	partialConfig, err := world.Definition.Config(ctx, definitionActor(owner), partialProject.ID)
	must(t, err)
	if len(partialConfig.AutomationTemplates) != 0 {
		t.Fatalf("partial selection copied automation: %+v", partialConfig.AutomationTemplates)
	}
	config.AutomationTemplates = nil
	preserved, err := world.Definition.PublishConfig(ctx, definitionActor(owner), project.ID, configmodel.ProjectContentInput{
		Revision: config.Revision, Modules: config.Modules, TaskTemplates: config.TaskTemplates,
		AutomationTemplates: config.AutomationTemplates, RecordNumberSeries: config.RecordNumberSeries,
	})
	must(t, err)
	if len(preserved.AutomationTemplates) != 1 {
		t.Fatal("ordinary project configuration publish dropped an omitted rule section")
	}

	presets[0].Name = "记录复核状态"
	draft, err = world.Definition.SaveTemplateDraft(ctx, definitionActor(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, AutomationTemplates: &presets,
	})
	must(t, err)
	_, err = world.Definition.PublishTemplateDraft(ctx, definitionActor(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
}

func TestAutomationMultiStepTemplateLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), "多步骤模板空间")
	must(t, err)
	template, err := world.Definition.CreateTemplate(ctx, definitionActor(owner), configmodel.CreateTemplateInput{
		Name: "多步骤自动化模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definitions := projectfixture.SampleDefinition()
	definitions.Revision = 1
	start, due := "2026-07-01", "2026-07-10"
	presets := []automationmodel.AutomationTemplate{{
		ID: "triage-multi", Name: "多步自动分诊",
		Trigger:        automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		ConditionMatch: "any",
		Conditions: []automationmodel.AutomationCondition{
			{FieldID: "priority", Operator: "any_of", Value: json.RawMessage(`["urgent"]`)},
			{Property: "due_date", Operator: "less", Value: json.RawMessage(`"2026-07-05"`)},
		},
		Actions: []automationmodel.AutomationAction{
			{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"待核实"`)}},
			{Kind: "set_dates", StartDate: &start, DueDate: &due},
		},
	}}
	draft, err := world.Definition.SaveTemplateDraft(ctx, definitionActor(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions, AutomationTemplates: &presets,
	})
	must(t, err)
	release, err := world.Definition.PublishTemplateDraft(ctx, definitionActor(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	if len(release.Configuration.AutomationTemplates) != 1 || release.Configuration.AutomationTemplates[0].ConditionMatch != "any" ||
		len(release.Configuration.AutomationTemplates[0].Actions) != 2 || !release.Configuration.AutomationTemplates[0].Action.IsZero() {
		t.Fatalf("template release lost multi-step automation fields: %+v", release.Configuration.AutomationTemplates)
	}

	create := configmodel.CreateProjectInput{Name: "多步骤模板项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision}
	preview, err := world.Definition.PreviewProjectCreation(ctx, definitionActor(owner), create)
	must(t, err)
	create.PreviewHash = preview.PreviewHash
	project, err := world.Definition.CreateProject(ctx, definitionActor(owner), create)
	must(t, err)
	credential := installStatusAutomationApp(t, world, owner, project)
	catalog, err := world.Automation.ListProjectAutomationTemplates(ctx, automationActor(owner), project.ID)
	must(t, err)
	if len(catalog.Items) != 1 || catalog.Items[0].ConditionMatch != "any" || len(catalog.Items[0].Actions) != 2 {
		t.Fatalf("project template catalog lost multi-step preset: %+v", catalog.Items)
	}
	activated, err := world.Automation.ActivateProjectAutomationTemplate(ctx, automationActor(owner), project.ID, "triage-multi",
		automationmodel.ActivateProjectAutomationTemplateInput{ExpectedConfigRevision: catalog.ConfigRevision, InstallationID: credential.Installation.ID})
	must(t, err)
	if !activated.Enabled || activated.ConditionMatch != "any" || len(activated.Actions) != 2 || !activated.Action.IsZero() {
		t.Fatalf("activated rule lost multi-step fields: %+v", activated)
	}

	createdItem, err := world.WorkItems.CreateRecord(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "模板触发缺陷", Schedule: &workitemmodel.Schedule{DueDate: "2026-07-02"},
	}, "")
	must(t, err)
	drainAutomation(t, ctx, world)
	after, err := world.WorkItems.Record(ctx, workItemActor(owner), project.ID, createdItem.ID)
	must(t, err)
	if string(after.Values["evidence"]) != `"待核实"` || after.Schedule == nil || after.Schedule.StartDate != start || after.Schedule.DueDate != due {
		t.Fatalf("activated multi-step template rule did not execute both steps: %+v", after)
	}

	// Capture template from project: keep portable multi-step rule, exclude multi-step rule with space-scoped channel action.
	channelID, err := uuid.NewV7()
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO notification_channels
		(tenant_id,space_id,id,name,kind,endpoint_host,endpoint_ciphertext,webhook_signing_seed,
			enabled,created_by_member_id,updated_by_member_id)
		VALUES ($1,$2,$3,'模板过滤渠道','webhook','example.org',$4,$5,true,$6,$6)`,
		owner.TenantID, space.ID, channelID, make([]byte, 29), make([]byte, 32), owner.MemberID)
	must(t, err)
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(owner), project.ID, "channel-multi", automationmodel.AutomationRuleInput{
		Name: "含渠道的多步规则", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Actions: []automationmodel.AutomationAction{
			{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"ok"`)}},
			{Kind: "send_channel_message", ChannelID: channelID.String(), NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "通知"}},
		},
	})
	must(t, err)
	// Add a standalone portable multi-step rule directly on the project to verify capture from automation_rule_revisions.
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(owner), project.ID, "captured-multi", automationmodel.AutomationRuleInput{
		Name: "项目新增多步规则", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger:        automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		ConditionMatch: "any",
		Conditions: []automationmodel.AutomationCondition{
			{FieldID: "priority", Operator: "not_equals", Value: json.RawMessage(`"low"`)},
			{Property: "assignee", Operator: "is_empty"},
		},
		Actions: []automationmodel.AutomationAction{
			{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"已捕获"`)}},
			{Kind: "set_dates", StartDate: &start, DueDate: &due},
		},
	})
	must(t, err)
	captured, err := world.Definition.CreateTemplate(ctx, definitionActor(owner), configmodel.CreateTemplateInput{
		Name: "从多步项目另存", ProjectID: project.ID,
	})
	must(t, err)
	capturedRelease, err := world.Definition.TemplateRelease(ctx, definitionActor(owner), captured.ID, captured.Revision)
	must(t, err)
	capturedByID := make(map[string]automationmodel.AutomationTemplate, len(capturedRelease.Configuration.AutomationTemplates))
	for _, p := range capturedRelease.Configuration.AutomationTemplates {
		capturedByID[p.ID] = p
	}
	capturedRule, hasCaptured := capturedByID["captured-multi"]
	if len(capturedRelease.Configuration.AutomationTemplates) != 2 || !hasCaptured ||
		capturedRule.ConditionMatch != "any" || len(capturedRule.Actions) != 2 || !capturedRule.Action.IsZero() ||
		capturedByID["triage-multi"].ConditionMatch != "any" || len(capturedByID["triage-multi"].Actions) != 2 ||
		slices.ContainsFunc(capturedRelease.Configuration.AutomationTemplates, func(p automationmodel.AutomationTemplate) bool { return p.ID == "channel-multi" }) {
		t.Fatalf("captured template did not preserve portable multi-step rules or leaked channel rule: %+v", capturedRelease.Configuration.AutomationTemplates)
	}
}
