package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestBatchProjectTemplateUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "批量升级部门")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "任务标准", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "待办项",
			FieldBindings: []store.ProjectFieldBinding{{FieldID: "note"}}}},
		Fields: []store.ProjectField{{ID: "note", Key: "note", Name: "记录", Kind: "text"}},
	}
	release := func(base int64, definition store.ProjectDefinition) store.ProjectTemplateRelease {
		t.Helper()
		saved, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: base, Name: template.Name, Definition: &definition,
		})
		must(t, err)
		release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: saved.DraftRevision})
		must(t, err)
		return release
	}
	first := release(1, definition)
	newProject := func(name string) store.Project {
		t.Helper()
		project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
		})
		must(t, err)
		return project
	}
	local, clean, unselected := newProject("有本地修改"), newProject("直接升级"), newProject("明确不选")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), clean.ID, member.MemberID, "admin")
	must(t, err)
	candidates, err := definitionServiceForTest(repo).TemplateUpgradeProjects(ctx, definitionActorForTest(member), template.ID)
	must(t, err)
	if len(candidates) != 1 || candidates[0].ProjectID != clean.ID {
		t.Fatalf("project administrator candidate scope: %+v", candidates)
	}
	current, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), local.ID)
	must(t, err)
	current.Configuration.Types[0].Name = "项目自己定义的名称"
	saved, err := definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), local.ID, store.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: current.Configuration,
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), local.ID, store.PublishProjectDefinitionDraftInput{
		Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
	})
	must(t, err)
	existing, err := createRecordForTest(repo, ctx, admin, local.ID, store.CreateRecordInput{
		TypeID: "issue", Title: "已有工作项", Values: map[string]json.RawMessage{"note": json.RawMessage(`"历史记录"`)},
	}, "")
	must(t, err)

	definition.Types[0].Name = "模板更新后的名称"
	definition.Types[0].FieldBindings = nil
	definition.Fields = nil
	target := release(first.DraftRevision, definition)
	input := store.ProjectTemplateUpgradeInput{TemplateRevision: target.Revision,
		Projects: []store.ProjectTemplateUpgradeSelection{{ProjectID: local.ID}, {ProjectID: clean.ID}}}
	unauthorized, err := definitionServiceForTest(repo).PreviewTemplateUpgrade(ctx, definitionActorForTest(member), template.ID, input)
	must(t, err)
	if unauthorized.Projects[0].Status != "blocked" || unauthorized.Projects[1].Status != "ready" {
		t.Fatalf("preview did not enforce per-project authorization: %+v", unauthorized)
	}
	preview, err := definitionServiceForTest(repo).PreviewTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, input)
	must(t, err)
	if preview.Projects[0].Status != "conflicts" || preview.Projects[1].Status != "ready" ||
		!slices.ContainsFunc(preview.Projects[0].Changes, func(change store.ProjectTemplateUpgradeChange) bool {
			return change.ID == "definition.fields/note" && change.Protected
		}) {
		t.Fatalf("wrong upgrade preview: %+v", preview)
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), clean.ID)
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), clean.ID, store.ProjectContentInput{
		Revision: config.Revision, Modules: []store.Module{{ID: "local-issue", TypeID: "issue", Name: "项目导航"}},
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).ApplyTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, store.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_template_upgrade_preview")

	preview, err = definitionServiceForTest(repo).PreviewTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, input)
	must(t, err)
	applied, err := definitionServiceForTest(repo).ApplyTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, store.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if applied.Projects[0].Status != "drafted" || applied.Projects[1].Status != "published" {
		t.Fatalf("wrong upgrade results: %+v", applied)
	}
	checkVersion := func(project store.Project, want int64) {
		t.Helper()
		var have int64
		must(t, db.QueryRowContext(ctx, `SELECT template_revision FROM projects WHERE (tenant_id,id)=($1,$2)`,
			admin.TenantID, project.ID).Scan(&have))
		if have != want {
			t.Fatalf("project %s has template revision %d, want %d", project.ID, have, want)
		}
	}
	checkVersion(local, first.Revision)
	checkVersion(clean, target.Revision)
	checkVersion(unselected, first.Revision)
	localDraft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), local.ID)
	must(t, err)
	if localDraft.Configuration.Types[0].Name != "项目自己定义的名称" || len(localDraft.Configuration.Fields) != 1 {
		t.Fatalf("draft lost local values or the protected field: %+v", localDraft)
	}
	record, err := readWorkItemRecord(repo, ctx, admin, local.ID, existing.ID)
	must(t, err)
	if record.Revision != existing.Revision || string(record.Values["note"]) != `"历史记录"` {
		t.Fatalf("upgrade modified the work item: %+v", record)
	}
	conflict := slices.IndexFunc(preview.Projects[0].Changes, func(change store.ProjectTemplateUpgradeChange) bool {
		return change.ID == "definition.types/issue" && change.Action == "conflict"
	})
	if conflict < 0 {
		t.Fatalf("type name conflict missing: %+v", preview.Projects[0].Changes)
	}
	input.Projects = []store.ProjectTemplateUpgradeSelection{{ProjectID: local.ID,
		Resolutions: map[string]string{preview.Projects[0].Changes[conflict].ID: "template"}}}
	preview, err = definitionServiceForTest(repo).PreviewTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, input)
	must(t, err)
	applied, err = definitionServiceForTest(repo).ApplyTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, store.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if applied.Projects[0].Status != "published" {
		t.Fatalf("resolved project wasn't published: %+v", applied)
	}
	checkVersion(local, target.Revision)
	checkVersion(unselected, first.Revision)
}

func TestProjectTemplateUpgradeSharedViewOwnershipOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "模板视图升级空间")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{
		Name: "共享视图模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := store.ProjectDefinition{Types: []store.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "工单"}}}
	firstViews := []store.ProjectTemplateSharedView{
		{SourceID: "template-obsolete", ViewInput: store.ViewInput{Name: "过时模板视图", Visibility: "shared", TypeID: "issue", Mode: "list"}},
		{SourceID: "template-customizable", ViewInput: store.ViewInput{Name: "可修改模板视图", Visibility: "shared", TypeID: "issue", Mode: "list"}},
		{SourceID: "template-rename", ViewInput: store.ViewInput{Name: "待改名模板视图", Visibility: "shared", TypeID: "issue", Mode: "list"}},
	}
	publishTemplate := func(base int64, views []store.ProjectTemplateSharedView) store.ProjectTemplateRelease {
		t.Helper()
		draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: base, Name: template.Name, Definition: &definition, SharedViews: &views,
		})
		must(t, err)
		release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release
	}
	first := publishTemplate(1, firstViews)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{
		Name: "有自定义共享视图的项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	viewsReader := newTestViewsReader(t, db, repo)
	inherited, err := viewsReader.Views(ctx, owner, project.ID)
	must(t, err)
	getInherited := func(name string) store.SavedView {
		t.Helper()
		index := slices.IndexFunc(inherited, func(view store.SavedView) bool { return view.Name == name })
		if index < 0 {
			t.Fatalf("inherited view %q missing: %+v", name, inherited)
		}
		return inherited[index]
	}
	obsolete, customized := getInherited(firstViews[0].Name), getInherited(firstViews[1].Name)
	renamed := getInherited(firstViews[2].Name)
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", obsolete.ID, obsolete.Name)
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", customized.ID, customized.Name)
	edit := customized.ViewInput
	edit.Name = "项目改名后的模板视图"
	customized, err = viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(owner), project.ID, customized.ID, store.ProjectViewEditInput{ViewInput: edit, Revision: customized.SettingsRevision})
	must(t, err)
	local, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(owner), project.ID, store.ViewInput{
		Name: "项目自己新建的共享视图", Visibility: "shared", TypeID: "issue", Mode: "list", Search: "本地关键词",
	})
	must(t, err)

	addition := store.ProjectTemplateSharedView{SourceID: "template-new",
		ViewInput: store.ViewInput{Name: "升级新增视图", Visibility: "shared", TypeID: "issue", Mode: "list"}}
	replacement := firstViews[2]
	replacement.Name = "升级改名视图"
	target := publishTemplate(first.DraftRevision, []store.ProjectTemplateSharedView{addition, replacement})
	input := store.ProjectTemplateUpgradeInput{TemplateRevision: target.Revision,
		Projects: []store.ProjectTemplateUpgradeSelection{{ProjectID: project.ID}}}
	preview, err := definitionServiceForTest(repo).PreviewTemplateUpgrade(ctx, definitionActorForTest(owner), template.ID, input)
	must(t, err)
	if len(preview.Projects) != 1 || preview.Projects[0].Status != "conflicts" {
		t.Fatalf("deleting a customized inherited view must conflict: %+v", preview)
	}
	changes := preview.Projects[0].Changes
	hasChange := func(id, action string) bool {
		return slices.ContainsFunc(changes, func(change store.ProjectTemplateUpgradeChange) bool {
			return change.Section == "sharedViews" && change.ObjectID == id && change.Action == action && change.Resolution == ""
		})
	}
	if !hasChange(obsolete.ID, "remove") || !hasChange(customized.ID, "conflict") {
		t.Fatalf("preview did not distinguish the unchanged and customized inherited views: %+v", changes)
	}
	applied, err := definitionServiceForTest(repo).ApplyTemplateUpgrade(ctx, definitionActorForTest(owner), template.ID, store.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if len(applied.Projects) != 1 || applied.Projects[0].Status != "drafted" {
		t.Fatalf("view conflict should leave a draft for confirmation: %+v", applied)
	}
	draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	confirmation, err := definitionServiceForTest(repo).PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	if !confirmation.CanPublish {
		t.Fatalf("upgrade could not publish after accepting default conflict resolution: %+v", confirmation)
	}
	_, err = definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, PreviewHash: confirmation.PreviewHash,
	})
	must(t, err)
	for _, expected := range []store.SavedView{local, customized} {
		actual, err := viewsReader.View(ctx, owner, project.ID, expected.ID)
		must(t, err)
		expectedInput := expected.ViewInput
		expectedInput.Revision = 0
		if !reflect.DeepEqual(actual.ViewInput, expectedInput) || actual.SettingsRevision != expected.SettingsRevision {
			t.Fatalf("upgrade changed the retained view %s: got %+v, want %+v", expected.ID, actual.ViewInput, expectedInput)
		}
	}
	_, err = viewsReader.View(ctx, owner, project.ID, obsolete.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", obsolete.ID, "")
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", customized.ID, customized.Name)
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", local.ID, local.Name)
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", renamed.ID, replacement.Name)
	inherited, err = viewsReader.Views(ctx, owner, project.ID)
	must(t, err)
	added := getInherited(addition.Name)
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", added.ID, added.Name)
	recycled, err := viewsServiceForTest(repo).ViewRecycleBin(ctx, viewsActorForTest(owner), project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(recycled.Items) != 1 || recycled.Items[0].ID != obsolete.ID {
		t.Fatalf("upgrade should recycle only the unchanged removed template view: %+v", recycled.Items)
	}
}
