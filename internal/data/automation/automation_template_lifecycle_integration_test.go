package automation_test

import (
	"encoding/json"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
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
