package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTaskCreateFormAdoptionOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "任务表单版本")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[1].IsTask = true
	draft.Types[1].CreateFormID = "task_create"
	draft.Types[1].FieldBindings[0].DefaultValue = json.RawMessage(`"urgent"`)
	draft.Types[1].FieldBindings[0].Required = true
	draft.Types[1].FieldBindings = append(draft.Types[1].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "evidence"})
	draft.Forms = append(draft.Forms, configmodel.ProjectForm{ID: "task_create", Key: "task_create", Name: "任务新建", TypeID: "requirement", Context: "create",
		Fields: []configmodel.ProjectFormField{{FieldID: "priority"}, {FieldID: "evidence"}},
	})
	first := publishDefinitionTemplate(t, repo, admin, space.ID, draft)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "待采用", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "pack", Name: "任务包", ParentTypeID: "bug", Items: []configmodel.TaskTemplateItem{
		{ID: "step", TypeID: "requirement", Title: "自动使用类型默认值"},
	}}}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	legacyTemplate, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(admin), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "旧版已发布模板"})
	must(t, err)

	draft.Forms[1].Fields = []configmodel.ProjectFormField{{FieldID: "evidence", RequiredWhen: &configmodel.ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}}}
	saved, err := stageDefinitionFixture(ctx, repo, admin, project.ID, config.Revision, draft)
	must(t, err)
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
	})
	must(t, err)
	if !slices.ContainsFunc(preview.AffectedTypes, func(impact configmodel.ProjectDefinitionPublishTypeImpact) bool {
		return impact.TypeID == "requirement"
	}) || !slices.ContainsFunc(preview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool {
		return issue.Code == "task_template_create_form_incompatible"
	}) {
		t.Fatalf("adoption preview missed the form-only change or incompatible task pack: %+v", preview)
	}
	_, err = adoptDefinitionFixture(ctx, repo, admin, project.ID, config.Revision, draft)
	requireDomainError(t, err, http.StatusConflict, "task_template_create_form_incompatible")
	unchanged, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if unchanged.Revision != config.Revision {
		t.Fatalf("failed adoption changed project configuration: %+v", unchanged)
	}

	config.TaskTemplates[0].Items[0].Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"verified"`)}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	config, err = adoptDefinitionFixture(ctx, repo, admin, project.ID, config.Revision, draft)
	must(t, err)
	form, err := repo.WorkItems.CreateRecordForm(ctx, workItemActor(admin), project.ID, "requirement")
	must(t, err)
	if form.ID != "task_create" || len(form.Fields) != 1 || form.Fields[0].RequiredWhen == nil ||
		string(form.ConditionValues["priority"]) != `"urgent"` {
		t.Fatalf("adoption did not enable the new form: config=%+v form=%+v", config, form)
	}
	cloned, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{TemplateID: legacyTemplate.ID, SpaceID: space.ID, Name: "从旧版模板创建"})
	must(t, err)
	clonedForm, err := repo.WorkItems.CreateRecordForm(ctx, workItemActor(admin), cloned.ID, "requirement")
	must(t, err)
	if clonedForm.ID != "task_create" || len(clonedForm.Fields) != 2 || clonedForm.Fields[1].RequiredWhen != nil {
		t.Fatalf("old template picked up a later creation form rule: %+v", clonedForm)
	}
}
