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
	space, err := repo.CreateSpace(ctx, owner, "自动化模板空间")
	must(t, err)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "缺陷自动化模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definitions := sampleSpaceConfiguration()
	definitions.Revision = 1
	presets := []store.AutomationTemplate{{
		ID: "fill-evidence", Name: "记录待验证", Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Conditions: []store.AutomationCondition{{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}},
		Action:     store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"待验证"`)}},
	}}
	draft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &definitions, AutomationTemplates: &presets,
	})
	must(t, err)
	first, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	if len(first.Configuration.AutomationTemplates) != 1 || first.Configuration.AutomationTemplates[0].ID != presets[0].ID {
		t.Fatalf("first template release lost its portable automation: %+v", first.Configuration.AutomationTemplates)
	}

	create := store.CreateProjectInput{Name: "显式采用自动化的项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision}
	defaultPreview, err := previewProjectInOwnSpace(repo, ctx, owner, create)
	must(t, err)
	if !defaultPreview.CanCreate || defaultPreview.Summary.AutomationTemplates != 0 {
		t.Fatalf("legacy creation unexpectedly included automation: %+v", defaultPreview)
	}
	defaultProject, err := createProjectInOwnSpace(repo, ctx, owner, create)
	must(t, err)
	defaultConfig, err := repo.Config(ctx, owner, defaultProject.ID)
	must(t, err)
	if len(defaultConfig.AutomationTemplates) != 0 {
		t.Fatal("legacy creation carried an automation template")
	}
	sections := []string{"automationTemplates"}
	create.Name, create.TemplateParts = "带有待启用规则的项目", &sections
	preview, err := previewProjectInOwnSpace(repo, ctx, owner, create)
	must(t, err)
	if !preview.CanCreate || preview.Summary.AutomationTemplates != 1 || !slices.ContainsFunc(preview.Issues, func(issue store.ConfigurationIssue) bool {
		return issue.Code == "project_creation_automation_binding_pending"
	}) {
		t.Fatalf("creation preview missed the pending executor: %+v", preview)
	}
	create.PreviewHash = preview.PreviewHash
	project, err := createProjectInOwnSpace(repo, ctx, owner, create)
	must(t, err)
	active, err := repo.ListAutomationRules(ctx, owner, project.ID)
	must(t, err)
	if len(active) != 0 {
		t.Fatalf("template activation bypassed the project executor grant: %+v", active)
	}
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	if len(config.AutomationTemplates) != 1 || config.AutomationTemplates[0].Name != presets[0].Name {
		t.Fatalf("creation lost the portable rule: %+v", config.AutomationTemplates)
	}
	config.AutomationTemplates = nil
	preserved, err := repo.PublishConfig(ctx, owner, project.ID, projectContent(config))
	must(t, err)
	if len(preserved.AutomationTemplates) != 1 {
		t.Fatal("ordinary project configuration publish dropped an omitted rule section")
	}

	presets[0].Name = "记录复核状态"
	draft, err = repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, AutomationTemplates: &presets,
	})
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
}
