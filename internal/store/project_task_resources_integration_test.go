package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestWorkflowTaskResourcesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "工序资源验收")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{
		Name: "交付工序资源", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := taskTemplateRoleWorkflowConfiguration()
	definition.Fields = []store.ProjectField{
		{ID: "note", Key: "note", Name: "说明", Kind: "text"},
		{ID: "secret", Key: "secret", Name: "受限说明", Kind: "text"},
	}
	definition.Types[1].RoleIDs = []string{"reviewer"}
	definition.Types[1].FieldBindings = []store.ProjectFieldBinding{
		{FieldID: "note"}, {FieldID: "secret", ReadRoleIDs: []string{"reviewer"}},
	}
	duration := 30
	definition.TaskResources = []store.ProjectTaskResource{{
		ID: "check", Key: "check", Name: "通用验收", TypeID: "task", WorkflowID: "verification",
		EstimateMinutes: &duration, InputFieldIDs: []string{"note"}, Values: map[string]json.RawMessage{"note": json.RawMessage(`"旧说明"`)},
	}, {
		ID: "hidden-check", Key: "hidden-check", Name: "受限工序", TypeID: "task", Values: map[string]json.RawMessage{"secret": json.RawMessage(`"内部"`)},
	}}
	packs := []store.TaskTemplate{
		{ID: "release", Name: "上线工序", ParentTypeID: "deliverable", Items: []store.TaskTemplateItem{
			{ID: "check-a", ResourceID: "check", Title: "发布验证", TypeID: "unrelated", WorkflowID: "foreign-workflow", AssigneeRoleID: "reviewer"},
		}},
		{ID: "separate", Name: "独立工序", ParentTypeID: "deliverable", Items: []store.TaskTemplateItem{
			{ID: "check-b", ResourceID: "check", Title: "需求验收"},
		}},
	}
	save := func(revision int64, resources *store.ProjectDefinition, tasks *[]store.TaskTemplate) store.ProjectTemplateDraft {
		t.Helper()
		draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: template.Name, Definition: resources, TaskTemplates: tasks,
		})
		must(t, err)
		return draft
	}
	publish := func(draft store.ProjectTemplateDraft) store.ProjectTemplateRelease {
		t.Helper()
		release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release
	}
	createProject := func(name string, release store.ProjectTemplateRelease) store.Project {
		t.Helper()
		project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	assertTask := func(item store.Record, ownerID, note string, minutes int, revision int64) {
		t.Helper()
		if item.OwnerID != ownerID || item.TypeID != "task" || item.WorkflowID != "verification" || item.Status != "review-ready" ||
			string(item.Values["note"]) != note || item.Schedule == nil || item.Schedule.EstimateMinutes == nil || *item.Schedule.EstimateMinutes != minutes {
			t.Fatalf("task does not use the effective resource and project revision: %+v", item)
		}
	}
	createParent := func(project store.Project, title string) store.Record {
		t.Helper()
		parent, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "deliverable", Title: title, RoleAssignments: map[string][]string{"reviewer": {editor.MemberID}},
		}, "")
		must(t, err)
		return parent
	}
	apply := func(project store.Project, parent store.Record, packID string) store.Record {
		t.Helper()
		result, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, parent.ID, packID, store.ApplyTaskTemplateInput{})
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
	preview, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(editor), template.ID, first.Revision)
	must(t, err)
	if preview.Definition == nil || len(preview.Definition.TaskResources) != 0 || preview.Configuration.TaskTemplates[0].Items[0].ResourceID != "" {
		t.Fatalf("member preview exposes task library references: %+v", preview)
	}
	_, err = readWorkItemWorkspace(repo, ctx, editor, project.ID)
	must(t, err)
	catalog, err := store.PlanningForTest(repo).TaskTemplateCatalog(ctx, editor, project.ID)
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
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "空间工序资源验收")
	must(t, err)
	minutes := 15
	definition := taskTemplateRoleWorkflowConfiguration()
	definition.TaskResources = []store.ProjectTaskResource{{ID: "check", Key: "check", Name: "验收", TypeID: "task", EstimateMinutes: &minutes}}
	publish := func(definition store.ProjectDefinition) definitionVersion {
		t.Helper()
		draft, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, definition)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
		must(t, err)
		return release
	}
	first := publish(definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "采用空间资源", SpaceID: space.ID}, first.Revision)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{{ID: "pack", Name: "项目工序", ParentTypeID: "deliverable", Items: []store.TaskTemplateItem{
		{ID: "local-check", Title: "阶段验收", ResourceID: "check", TypeID: "invalid-value"},
	}}}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	item := config.TaskTemplates[0].Items[0]
	if item.TypeID != "task" || item.EstimateMinutes == nil || *item.EstimateMinutes != 15 {
		t.Fatalf("project publication trusted caller-supplied linked fields: %+v", item)
	}
	definition.Revision = first.DraftRevision
	minutes = 45
	second := publish(definition)
	config, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, second.Revision)
	must(t, err)
	if item := config.TaskTemplates[0].Items[0]; item.EstimateMinutes == nil || *item.EstimateMinutes != 45 {
		t.Fatalf("adoption did not refresh project-local placements: %+v", item)
	}
	definition.Revision = second.DraftRevision
	definition.TaskResources = nil
	third := publish(definition)
	preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, third.Revision)
	must(t, err)
	if len(preview.Issues) != 1 || preview.Issues[0].Code != "invalid_task_resource_reference" {
		t.Fatalf("resource deletion removed a linked asset without a conflict: %+v", preview)
	}
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, third.Revision)
	requireDomainError(t, err, http.StatusConflict, "invalid_task_resource_reference")
}
