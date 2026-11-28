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
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.CreateSpace(ctx, owner, "工序资源验收")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, editor.MemberID, "member")
	must(t, err)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "交付工序资源", SpaceID: space.ID, IndependentDefinitions: true, DraftOnly: true,
	})
	must(t, err)
	definition := taskTemplateRoleWorkflowConfiguration()
	definition.Fields = []store.SpaceField{
		{ID: "note", Key: "note", Name: "说明", Kind: "text"},
		{ID: "secret", Key: "secret", Name: "受限说明", Kind: "text"},
	}
	definition.Types[1].RoleIDs = []string{"reviewer"}
	definition.Types[1].FieldBindings = []store.SpaceFieldBinding{
		{FieldID: "note"}, {FieldID: "secret", ReadRoleIDs: []string{"reviewer"}},
	}
	duration := 30
	definition.TaskResources = []store.SpaceTaskResource{{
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
	save := func(revision int64, resources *store.SpaceConfiguration, tasks *[]store.TaskTemplate) store.ProjectTemplateDraft {
		t.Helper()
		draft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: template.Name, SpaceConfiguration: resources, TaskTemplates: tasks,
		})
		must(t, err)
		return draft
	}
	publish := func(draft store.ProjectTemplateDraft) store.ProjectTemplateRelease {
		t.Helper()
		release, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
		must(t, err)
		return release
	}
	createProject := func(name string, release store.ProjectTemplateRelease) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		_, err = repo.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	assertTask := func(item store.Record, ownerID, note string, minutes int, revision int64) {
		t.Helper()
		if item.OwnerID != ownerID || item.TypeID != "task" || item.WorkflowID != "verification" || item.Status != "review-ready" ||
			string(item.Values["note"]) != note || item.Schedule == nil || item.Schedule.EstimateMinutes == nil || *item.Schedule.EstimateMinutes != minutes ||
			item.DefinitionSource == nil || item.DefinitionSource.TemplateRevision != revision {
			t.Fatalf("task does not use the effective resource and project revision: %+v", item)
		}
	}
	createParent := func(project store.Project, title string) store.Record {
		t.Helper()
		parent, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "deliverable", Title: title, RoleAssignments: map[string][]string{"reviewer": {editor.MemberID}},
		}, "")
		must(t, err)
		return parent
	}
	apply := func(project store.Project, parent store.Record, packID string) store.Record {
		t.Helper()
		result, err := repo.ApplyTaskTemplate(ctx, owner, project.ID, parent.ID, packID, store.ApplyTaskTemplateInput{})
		must(t, err)
		if len(result.Items) != 1 {
			t.Fatalf("expected one applied task, got %+v", result)
		}
		return result.Items[0]
	}
	draft := save(1, &definition, &packs)
	first := publish(draft)
	project := createProject("正在执行的项目", first)
	old := createProject("保留旧资源版本", first)
	preview, err := repo.TemplateRelease(ctx, editor, template.ID, first.Revision)
	must(t, err)
	if preview.SpaceConfiguration == nil || len(preview.SpaceConfiguration.TaskResources) != 0 || preview.Configuration.TaskTemplates[0].Items[0].ResourceID != "" {
		t.Fatalf("member preview exposes task library references: %+v", preview)
	}
	workspace, err := repo.Workspace(ctx, editor, project.ID)
	must(t, err)
	if workspace.DefinitionConfiguration == nil || len(workspace.DefinitionConfiguration.TaskResources) != 0 {
		t.Fatalf("member workspace exposes task library: %+v", workspace.DefinitionConfiguration)
	}
	catalog, err := repo.TaskTemplateCatalog(ctx, editor, project.ID)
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
	second := publish(save(draft.DraftRevision, &definition, &detached))
	nextRevision := func(project store.Project, sections []string) store.ProjectConfig {
		t.Helper()
		config, err := repo.Config(ctx, owner, project.ID)
		must(t, err)
		input := store.ProjectTemplateUpgradeInput{TemplateRevision: second.Revision, ExpectedRevision: config.Revision, Sections: sections}
		plan, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
		must(t, err)
		if !plan.CanApply {
			t.Fatalf("resource upgrade should not be treated as a local edit: %+v", plan)
		}
		config, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, plan.PreviewHash)
		must(t, err)
		return config
	}
	linked := nextRevision(project, []string{"spaceConfiguration"}).TaskTemplates
	if len(linked) != 2 || *linked[0].Items[0].EstimateMinutes != 90 || *linked[1].Items[0].EstimateMinutes != 90 {
		t.Fatalf("adopting the business definition did not refresh both live links: %+v", linked)
	}
	adopted := nextRevision(project, []string{"taskTemplates"}).TaskTemplates
	if adopted[1].Items[0].ResourceID != "" || *adopted[1].Items[0].EstimateMinutes != 30 {
		t.Fatalf("upgrade lost detached effective fields: %+v", adopted)
	}
	replay := apply(project, parent, "release")
	assertTask(replay, parent.ID, `"旧说明"`, 30, first.Revision)
	if replay.ID != firstTask.ID {
		t.Fatalf("retry generated a different task after resource adoption: %q != %q", replay.ID, firstTask.ID)
	}
	newParent := createParent(project, "升级后的新父项")
	assertTask(apply(project, newParent, "release"), newParent.ID, `"新说明"`, 90, second.Revision)
	assertTask(apply(project, newParent, "separate"), newParent.ID, `"旧说明"`, 30, second.Revision)
	legacyParent := createParent(old, "旧模板的新父项")
	assertTask(apply(old, legacyParent, "release"), legacyParent.ID, `"旧说明"`, 30, first.Revision)

	definition.TaskResources = definition.TaskResources[1:]
	broken := save(second.DraftRevision, &definition, nil)
	validation, err := repo.ValidateTemplateDraftPublication(ctx, owner, template.ID, broken.DraftRevision)
	must(t, err)
	if validation.CanPublish || !slices.ContainsFunc(validation.Issues, func(issue store.TemplatePublicationIssue) bool {
		return issue.Code == "invalid_task_resource_reference" && issue.Location != nil && issue.Location.Section == "taskTemplates" &&
			issue.Location.ID == "release" && issue.Location.ItemID == "check-a"
	}) {
		t.Fatalf("dangling task resource did not point to the referencing draft item: %+v", validation)
	}
	_, err = repo.PublishTemplateDraft(ctx, owner, template.ID, broken.DraftRevision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_resource_reference")

	donor, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "辅助字段来源", SpaceID: space.ID, IndependentDefinitions: true, DraftOnly: true,
	})
	must(t, err)
	donorDefinition := store.SpaceConfiguration{Fields: []store.SpaceField{{ID: "unrelated-note", Key: "unrelated-note", Name: "备注", Kind: "text"}}}
	donorDraft, err := repo.SaveTemplateDraft(ctx, owner, donor.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: donor.Name, SpaceConfiguration: &donorDefinition,
	})
	must(t, err)
	donorRelease, err := repo.PublishTemplateDraft(ctx, owner, donor.ID, donorDraft.DraftRevision)
	must(t, err)
	importInput := store.ProjectTemplateImportInput{
		SourceTemplateID: donor.ID, SourceTemplateRevision: donorRelease.Revision, ExpectedDraftRevision: broken.DraftRevision,
		Selections: []store.SpaceDefinitionRef{{Kind: "field", ID: "unrelated-note"}},
	}
	importPreview, err := repo.PreviewProjectTemplateImport(ctx, owner, template.ID, importInput)
	must(t, err)
	if !importPreview.CanImport {
		t.Fatalf("unrelated component import should retain the existing draft issue: %+v", importPreview)
	}
	updated, err := repo.ImportProjectTemplate(ctx, owner, template.ID, importInput, importPreview.PreviewHash)
	must(t, err)
	existingPacks := updated.Configuration.TaskTemplates
	preserved := &existingPacks[0].Items[0]
	if preserved.ResourceID != "check" || preserved.TypeID != "task" || preserved.WorkflowID != "verification" ||
		preserved.EstimateMinutes == nil || *preserved.EstimateMinutes != 90 || string(preserved.Values["note"]) != `"新说明"` ||
		!slices.Equal(preserved.InputFieldIDs, []string{"note"}) {
		t.Fatalf("unrelated import erased the item's fallback for detaching a missing resource: %+v", preserved)
	}
	preserved.ResourceID = ""
	repaired := publish(save(updated.DraftRevision, nil, &existingPacks))
	newest := createProject("已解除缺失资源绑定", repaired)
	repairedParent := createParent(newest, "完成导入后的父项")
	assertTask(apply(newest, repairedParent, "release"), repairedParent.ID, `"新说明"`, 90, repaired.Revision)
}

func TestAdoptedSpaceTaskResourcesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, admin, "空间工序资源验收")
	must(t, err)
	minutes := 15
	definition := taskTemplateRoleWorkflowConfiguration()
	definition.TaskResources = []store.SpaceTaskResource{{ID: "check", Key: "check", Name: "验收", TypeID: "task", EstimateMinutes: &minutes}}
	publish := func(definition store.SpaceConfiguration) store.SpaceRelease {
		t.Helper()
		draft, err := repo.SaveSpaceDraft(ctx, admin, space.ID, definition)
		must(t, err)
		release, err := repo.PublishSpaceDraft(ctx, admin, space.ID, draft.Revision)
		must(t, err)
		return release
	}
	first := publish(definition)
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "采用空间资源", SpaceID: space.ID, SpaceReleaseRevision: first.Revision})
	must(t, err)
	config, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{{ID: "pack", Name: "项目工序", ParentTypeID: "deliverable", Items: []store.TaskTemplateItem{
		{ID: "local-check", Title: "阶段验收", ResourceID: "check", TypeID: "invalid-value"},
	}}}
	config, err = repo.PublishConfig(ctx, admin, project.ID, config)
	must(t, err)
	item := config.TaskTemplates[0].Items[0]
	if item.TypeID != "task" || item.EstimateMinutes == nil || *item.EstimateMinutes != 15 {
		t.Fatalf("project publication trusted caller-supplied linked fields: %+v", item)
	}
	definition.Revision = first.DraftRevision
	minutes = 45
	second := publish(definition)
	config, err = repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, config.Revision, second.Revision)
	must(t, err)
	if item := config.TaskTemplates[0].Items[0]; item.EstimateMinutes == nil || *item.EstimateMinutes != 45 {
		t.Fatalf("adoption did not refresh project-local placements: %+v", item)
	}
	definition.Revision = second.DraftRevision
	definition.TaskResources = nil
	third := publish(definition)
	preview, err := repo.PreviewProjectSpaceRelease(ctx, admin, project.ID, third.Revision)
	must(t, err)
	if len(preview.Issues) != 1 || preview.Issues[0].Code != "invalid_task_resource_reference" {
		t.Fatalf("resource deletion removed a linked asset without a conflict: %+v", preview)
	}
	_, err = repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, config.Revision, third.Revision)
	requireDomainError(t, err, http.StatusConflict, "invalid_task_resource_reference")
}
