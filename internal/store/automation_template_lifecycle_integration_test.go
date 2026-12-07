package store_test

import (
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseAutomationTemplateLifecycle(t *testing.T, repo *store.Store, owner store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "自动化模板空间")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{
		Name: "缺陷自动化模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definitions := sampleProjectDefinition()
	definitions.Revision = 1
	presets := []store.AutomationTemplate{{
		ID: "fill-evidence", Name: "记录待验证", Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Conditions: []store.AutomationCondition{{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}},
		Action:     store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"待验证"`)}},
	}}
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions, AutomationTemplates: &presets,
	})
	must(t, err)
	first, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	if len(first.Configuration.AutomationTemplates) != 1 || first.Configuration.AutomationTemplates[0].ID != presets[0].ID {
		t.Fatalf("first template release lost its portable automation: %+v", first.Configuration.AutomationTemplates)
	}

	create := store.CreateProjectInput{Name: "带有待启用规则的项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision}
	preview, err := previewProjectInOwnSpace(repo, ctx, owner, create)
	must(t, err)
	if !preview.CanCreate || preview.Summary.AutomationTemplates != 1 || preview.TemplateParts == nil ||
		!slices.Contains(*preview.TemplateParts, "automationTemplates") || !slices.ContainsFunc(preview.Issues, func(issue store.ConfigurationIssue) bool {
		return issue.Code == "project_creation_automation_binding_pending"
	}) {
		t.Fatalf("creation preview missed the pending executor: %+v", preview)
	}
	create.PreviewHash = preview.PreviewHash
	project, err := createProjectInOwnSpace(repo, ctx, owner, create)
	must(t, err)
	active, err := store.AutomationServiceForTest(repo).ListAutomationRules(ctx, store.AutomationActorForTest(owner), project.ID)
	must(t, err)
	if len(active) != 0 {
		t.Fatalf("template activation bypassed the project executor grant: %+v", active)
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if len(config.AutomationTemplates) != 1 || config.AutomationTemplates[0].Name != presets[0].Name {
		t.Fatalf("creation lost the portable rule: %+v", config.AutomationTemplates)
	}
	sections := []string{"modules"}
	create.Name, create.TemplateParts, create.PreviewHash = "仅复制模块的项目", &sections, ""
	partialProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), create)
	must(t, err)
	partialConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), partialProject.ID)
	must(t, err)
	if len(partialConfig.AutomationTemplates) != 0 {
		t.Fatalf("partial selection copied automation: %+v", partialConfig.AutomationTemplates)
	}
	config.AutomationTemplates = nil
	preserved, err := definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(config))
	must(t, err)
	if len(preserved.AutomationTemplates) != 1 {
		t.Fatal("ordinary project configuration publish dropped an omitted rule section")
	}

	presets[0].Name = "记录复核状态"
	draft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, AutomationTemplates: &presets,
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
}
