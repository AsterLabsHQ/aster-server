package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseTaskCreateFormAdoption(t *testing.T, ctx context.Context, repo *store.Store, admin store.Principal) {
	t.Helper()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "任务表单版本")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[1].IsTask = true
	draft.Types[1].CreateFormID = "task_create"
	draft.Types[1].FieldBindings[0].DefaultValue = json.RawMessage(`"urgent"`)
	draft.Types[1].FieldBindings[0].Required = true
	draft.Types[1].FieldBindings = append(draft.Types[1].FieldBindings, store.ProjectFieldBinding{FieldID: "evidence"})
	draft.Forms = append(draft.Forms, store.ProjectForm{ID: "task_create", Key: "task_create", Name: "任务新建", TypeID: "requirement", Context: "create",
		Fields: []store.ProjectFormField{{FieldID: "priority"}, {FieldID: "evidence"}},
	})
	saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	first, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "待采用", SpaceID: space.ID}, first.Revision)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{{ID: "pack", Name: "任务包", ParentTypeID: "bug", Items: []store.TaskTemplateItem{
		{ID: "step", TypeID: "requirement", Title: "自动使用类型默认值"},
	}}}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	legacyTemplate, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{ProjectID: project.ID, Name: "旧版已发布模板"})
	must(t, err)

	saved.Forms[1].Fields = []store.ProjectFormField{{FieldID: "evidence", RequiredWhen: &store.ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}}}
	saved, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved)
	must(t, err)
	second, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
	must(t, err)
	preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, second.Revision)
	must(t, err)
	if !slices.Contains(preview.UpdatedTypeIDs, "requirement") || !slices.ContainsFunc(preview.Issues, func(issue store.ConfigurationIssue) bool {
		return issue.Code == "task_template_create_form_incompatible"
	}) {
		t.Fatalf("adoption preview missed the form-only change or incompatible task pack: %+v", preview)
	}
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, second.Revision)
	requireDomainError(t, err, http.StatusConflict, "task_template_create_form_incompatible")
	unchanged, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if unchanged.Revision != config.Revision {
		t.Fatalf("failed adoption changed project configuration: %+v", unchanged)
	}

	config.TaskTemplates[0].Items[0].Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"verified"`)}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	config, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, second.Revision)
	must(t, err)
	form, err := readWorkItemCreateRecordForm(repo, ctx, admin, project.ID, "requirement")
	must(t, err)
	if form.ID != "task_create" || len(form.Fields) != 1 || form.Fields[0].RequiredWhen == nil ||
		string(form.ConditionValues["priority"]) != `"urgent"` {
		t.Fatalf("adoption did not enable the new form: config=%+v form=%+v", config, form)
	}
	cloned, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{TemplateID: legacyTemplate.ID, SpaceID: space.ID, Name: "从旧版模板创建"})
	must(t, err)
	clonedForm, err := readWorkItemCreateRecordForm(repo, ctx, admin, cloned.ID, "requirement")
	must(t, err)
	if clonedForm.ID != "task_create" || len(clonedForm.Fields) != 2 || clonedForm.Fields[1].RequiredWhen != nil {
		t.Fatalf("old template picked up a later creation form rule: %+v", clonedForm)
	}
}
