package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkflowTaskResourcesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "工序资源验收")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "交付工序资源", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := projectfixture.TaskTemplateRoleWorkflowDefinition()
	definition.Fields = []configmodel.ProjectField{
		{ID: "note", Key: "note", Name: "说明", Kind: "text"},
		{ID: "secret", Key: "secret", Name: "受限说明", Kind: "text"},
	}
	definition.Types[1].RoleIDs = []string{"reviewer"}
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{
		{FieldID: "note"}, {FieldID: "secret", ReadRoleIDs: []string{"reviewer"}},
	}
	duration := 30
	definition.TaskResources = []configmodel.ProjectTaskResource{{
		ID: "check", Key: "check", Name: "通用验收", TypeID: "task", WorkflowID: "verification",
		EstimateMinutes: &duration, InputFieldIDs: []string{"note"}, Values: map[string]json.RawMessage{"note": json.RawMessage(`"旧说明"`)},
	}, {
		ID: "hidden-check", Key: "hidden-check", Name: "受限工序", TypeID: "task", Values: map[string]json.RawMessage{"secret": json.RawMessage(`"内部"`)},
	}}
	packs := []configmodel.TaskTemplate{
		{ID: "release", Name: "上线工序", ParentTypeID: "deliverable", Items: []configmodel.TaskTemplateItem{
			{ID: "check-a", ResourceID: "check", Title: "发布验证", TypeID: "unrelated", WorkflowID: "foreign-workflow", AssigneeRoleID: "reviewer"},
		}},
		{ID: "separate", Name: "独立工序", ParentTypeID: "deliverable", Items: []configmodel.TaskTemplateItem{
			{ID: "check-b", ResourceID: "check", Title: "需求验收"},
		}},
	}
	save := func(revision int64, resources *configmodel.ProjectDefinition, tasks *[]configmodel.TaskTemplate) configmodel.ProjectTemplateDraft {
		t.Helper()
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: template.Name, Definition: resources, TaskTemplates: tasks,
		})
		must(t, err)
		return draft
	}
	publish := func(draft configmodel.ProjectTemplateDraft) configmodel.ProjectTemplateRelease {
		t.Helper()
		release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release
	}
	createProject := func(name string, release configmodel.ProjectTemplateRelease) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	assertTask := func(item workitemmodel.Record, ownerID, note string, minutes int, revision int64) {
		t.Helper()
		if item.OwnerID != ownerID || item.TypeID != "task" || item.WorkflowID != "verification" || item.Status != "review-ready" ||
			string(item.Values["note"]) != note || item.Schedule == nil || item.Schedule.EstimateMinutes == nil || *item.Schedule.EstimateMinutes != minutes {
			t.Fatalf("task does not use the effective resource and project revision: %+v", item)
		}
	}
	createParent := func(project definitionmodel.Project, title string) workitemmodel.Record {
		t.Helper()
		parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "deliverable", Title: title, RoleAssignments: map[string][]string{"reviewer": {editor.MemberID}},
		}, "")
		must(t, err)
		return parent
	}
	apply := func(project definitionmodel.Project, parent workitemmodel.Record, packID string) workitemmodel.Record {
		t.Helper()
		result, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(owner), project.ID, parent.ID, packID, planningfixture.ApplyTaskTemplateInput{})
		must(t, err)
		if len(result.Items) != 1 {
			t.Fatalf("expected one applied task, got %+v", result)
		}
		return result.Items[0]
	}
	draft := save(1, &definition, &packs)
	first := publish(draft)
	project := createProject("正在执行的项目", first)
	_ = createProject("保留旧资源版本", first)
	preview, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(editor), template.ID, first.Revision)
	must(t, err)
	if preview.Definition == nil || len(preview.Definition.TaskResources) != 0 || preview.Configuration.TaskTemplates[0].Items[0].ResourceID != "" {
		t.Fatalf("member preview exposes task library references: %+v", preview)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActor(editor), project.ID)
	must(t, err)
	catalog, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(editor), project.ID)
	must(t, err)
	if len(catalog.Items) != 2 || catalog.Items[0].Items[0].ResourceID != "" || !slices.Equal(catalog.Items[0].Items[0].InputFieldIDs, []string{"note"}) {
		t.Fatalf("ordinary catalog must retain effective authorized inputs only: %+v", catalog)
	}

	parent := createParent(project, "上线前已有父项")
	firstTask := apply(project, parent, "release")
	assertTask(firstTask, parent.ID, `"旧说明"`, 30, first.Revision)
	if firstTask.Title != "发布验证" || !slices.Equal(firstTask.AssigneeIDs, []string{editor.MemberID}) {
		t.Fatalf("resource override erased placement-specific task attributes: %+v", firstTask)
	}

	// Keep this existing materialization when removing the second placement's binding.
	detached := draft.Configuration.TaskTemplates
	detached[1].Items[0].ResourceID = ""
	duration = 90
	definition.TaskResources[0].Values = map[string]json.RawMessage{"note": json.RawMessage(`"新说明"`)}
	_ = publish(save(draft.DraftRevision, &definition, &detached))
}

func TestPublishedProjectTaskResourcesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "空间工序资源验收")
	must(t, err)
	minutes := 15
	definition := projectfixture.TaskTemplateRoleWorkflowDefinition()
	definition.TaskResources = []configmodel.ProjectTaskResource{{ID: "check", Key: "check", Name: "验收", TypeID: "task", EstimateMinutes: &minutes}}
	first := publishDefinitionTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "采用空间资源", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "pack", Name: "项目工序", ParentTypeID: "deliverable", Items: []configmodel.TaskTemplateItem{
		{ID: "local-check", Title: "阶段验收", ResourceID: "check", TypeID: "invalid-value"},
	}}}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	item := config.TaskTemplates[0].Items[0]
	if item.TypeID != "task" || item.EstimateMinutes == nil || *item.EstimateMinutes != 15 {
		t.Fatalf("project publication trusted caller-supplied linked fields: %+v", item)
	}
	minutes = 45
	config, err = adoptDefinitionFixture(ctx, repo, admin, project.ID, config.Revision, definition)
	must(t, err)
	if item := config.TaskTemplates[0].Items[0]; item.EstimateMinutes == nil || *item.EstimateMinutes != 45 {
		t.Fatalf("adoption did not refresh project-local placements: %+v", item)
	}
	definition.TaskResources = nil
	staged, err := stageDefinitionFixture(ctx, repo, admin, project.ID, config.Revision, definition)
	must(t, err)
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: staged.Revision, BaseProjectRevision: staged.BaseProjectRevision,
	})
	must(t, err)
	if len(preview.Issues) != 1 || preview.Issues[0].Code != "invalid_task_resource_reference" {
		t.Fatalf("resource deletion removed a linked asset without a conflict: %+v", preview)
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: staged.Revision, BaseProjectRevision: staged.BaseProjectRevision,
	})
	requireDomainError(t, err, http.StatusConflict, "invalid_task_resource_reference")
}
