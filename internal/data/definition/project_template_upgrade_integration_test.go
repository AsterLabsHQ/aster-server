package definition_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestBatchProjectTemplateUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "批量升级部门")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "任务标准", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "待办项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "note"}}}},
		Fields: []configmodel.ProjectField{{ID: "note", Key: "note", Name: "记录", Kind: "text"}},
	}
	release := func(base int64, definition configmodel.ProjectDefinition) configmodel.ProjectTemplateRelease {
		t.Helper()
		saved, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: base, Name: template.Name, Definition: &definition,
		})
		must(t, err)
		release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: saved.DraftRevision})
		must(t, err)
		return release
	}
	first := release(1, definition)
	newProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
		})
		must(t, err)
		return project
	}
	local, clean, unselected := newProject("有本地修改"), newProject("直接升级"), newProject("明确不选")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), clean.ID, member.MemberID, "admin")
	must(t, err)
	candidates, err := repo.Definition.TemplateUpgradeProjects(ctx, definitionActorForTest(member), template.ID)
	must(t, err)
	if len(candidates) != 1 || candidates[0].ProjectID != clean.ID {
		t.Fatalf("project administrator candidate scope: %+v", candidates)
	}
	current, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(admin), local.ID)
	must(t, err)
	current.Configuration.Types[0].Name = "项目自己定义的名称"
	saved, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), local.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: current.Configuration,
	})
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), local.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
	})
	must(t, err)
	existing, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), local.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "issue", Title: "已有工作项", Values: map[string]json.RawMessage{"note": json.RawMessage(`"历史记录"`)},
	}, "")
	must(t, err)

	definition.Types[0].Name = "模板更新后的名称"
	definition.Types[0].FieldBindings = nil
	definition.Fields = nil
	target := release(first.DraftRevision, definition)
	input := configmodel.ProjectTemplateUpgradeInput{TemplateRevision: target.Revision,
		Projects: []configmodel.ProjectTemplateUpgradeSelection{{ProjectID: local.ID}, {ProjectID: clean.ID}}}
	unauthorized, err := repo.Definition.PreviewTemplateUpgrade(ctx, definitionActorForTest(member), template.ID, input)
	must(t, err)
	if unauthorized.Projects[0].Status != "blocked" || unauthorized.Projects[1].Status != "ready" {
		t.Fatalf("preview did not enforce per-project authorization: %+v", unauthorized)
	}
	preview, err := repo.Definition.PreviewTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, input)
	must(t, err)
	if preview.Projects[0].Status != "conflicts" || preview.Projects[1].Status != "ready" ||
		!slices.ContainsFunc(preview.Projects[0].Changes, func(change configmodel.ProjectTemplateUpgradeChange) bool {
			return change.ID == "definition.fields/note" && change.Protected
		}) {
		t.Fatalf("wrong upgrade preview: %+v", preview)
	}
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), clean.ID)
	must(t, err)
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), clean.ID, configmodel.ProjectContentInput{
		Revision: config.Revision, Modules: []configmodel.Module{{ID: "local-issue", TypeID: "issue", Name: "项目导航"}},
	})
	must(t, err)
	_, err = repo.Definition.ApplyTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, configmodel.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_template_upgrade_preview")

	preview, err = repo.Definition.PreviewTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, input)
	must(t, err)
	applied, err := repo.Definition.ApplyTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, configmodel.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if applied.Projects[0].Status != "drafted" || applied.Projects[1].Status != "published" {
		t.Fatalf("wrong upgrade results: %+v", applied)
	}
	checkVersion := func(project definitionmodel.Project, want int64) {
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
	localDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(admin), local.ID)
	must(t, err)
	if localDraft.Configuration.Types[0].Name != "项目自己定义的名称" || len(localDraft.Configuration.Fields) != 1 {
		t.Fatalf("draft lost local values or the protected field: %+v", localDraft)
	}
	record, err := repo.WorkItems.Record(ctx, workItemActor(admin), local.ID, existing.ID)
	must(t, err)
	if record.Revision != existing.Revision || string(record.Values["note"]) != `"历史记录"` {
		t.Fatalf("upgrade modified the work item: %+v", record)
	}
	conflict := slices.IndexFunc(preview.Projects[0].Changes, func(change configmodel.ProjectTemplateUpgradeChange) bool {
		return change.ID == "definition.types/issue" && change.Action == "conflict"
	})
	if conflict < 0 {
		t.Fatalf("type name conflict missing: %+v", preview.Projects[0].Changes)
	}
	input.Projects = []configmodel.ProjectTemplateUpgradeSelection{{ProjectID: local.ID,
		Resolutions: map[string]string{preview.Projects[0].Changes[conflict].ID: "template"}}}
	preview, err = repo.Definition.PreviewTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, input)
	must(t, err)
	applied, err = repo.Definition.ApplyTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, configmodel.ApplyProjectTemplateUpgradeInput{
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
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "模板视图升级空间")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "共享视图模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "工单"}}}
	firstViews := []configmodel.ProjectTemplateSharedView{
		{SourceID: "template-obsolete", ViewInput: configmodel.ViewInput{Name: "过时模板视图", Visibility: "shared", TypeID: "issue", Mode: "list"}},
		{SourceID: "template-customizable", ViewInput: configmodel.ViewInput{Name: "可修改模板视图", Visibility: "shared", TypeID: "issue", Mode: "list"}},
		{SourceID: "template-rename", ViewInput: configmodel.ViewInput{Name: "待改名模板视图", Visibility: "shared", TypeID: "issue", Mode: "list"}},
	}
	publishTemplate := func(base int64, views []configmodel.ProjectTemplateSharedView) configmodel.ProjectTemplateRelease {
		t.Helper()
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: base, Name: template.Name, Definition: &definition, SharedViews: &views,
		})
		must(t, err)
		release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release
	}
	first := publishTemplate(1, firstViews)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
		Name: "有自定义共享视图的项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	inherited, err := readTemplateViews(ctx, repo, testSubject(owner), project.ID)
	must(t, err)
	getInherited := func(name string) viewsmodel.SavedView {
		t.Helper()
		index := slices.IndexFunc(inherited, func(view viewsmodel.SavedView) bool { return view.Name == name })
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
	customized, err = repo.Views.UpdateView(ctx, viewActor(owner), project.ID, customized.ID, viewsmodel.ProjectViewEditInput{ViewInput: edit, Revision: customized.SettingsRevision})
	must(t, err)
	local, err := repo.Views.CreateView(ctx, viewActor(owner), project.ID, configmodel.ViewInput{
		Name: "项目自己新建的共享视图", Visibility: "shared", TypeID: "issue", Mode: "list", Search: "本地关键词",
	})
	must(t, err)
	local, err = readTemplateView(ctx, repo, testSubject(owner), project.ID, local.ID)
	must(t, err)
	customized, err = readTemplateView(ctx, repo, testSubject(owner), project.ID, customized.ID)
	must(t, err)

	addition := configmodel.ProjectTemplateSharedView{SourceID: "template-new",
		ViewInput: configmodel.ViewInput{Name: "升级新增视图", Visibility: "shared", TypeID: "issue", Mode: "list"}}
	replacement := firstViews[2]
	replacement.Name = "升级改名视图"
	target := publishTemplate(first.DraftRevision, []configmodel.ProjectTemplateSharedView{addition, replacement})
	input := configmodel.ProjectTemplateUpgradeInput{TemplateRevision: target.Revision,
		Projects: []configmodel.ProjectTemplateUpgradeSelection{{ProjectID: project.ID}}}
	preview, err := repo.Definition.PreviewTemplateUpgrade(ctx, definitionActorForTest(owner), template.ID, input)
	must(t, err)
	if len(preview.Projects) != 1 || preview.Projects[0].Status != "conflicts" {
		t.Fatalf("deleting a customized inherited view must conflict: %+v", preview)
	}
	changes := preview.Projects[0].Changes
	hasChange := func(id, action string) bool {
		return slices.ContainsFunc(changes, func(change configmodel.ProjectTemplateUpgradeChange) bool {
			return change.Section == "sharedViews" && change.ObjectID == id && change.Action == action && change.Resolution == ""
		})
	}
	if !hasChange(obsolete.ID, "remove") || !hasChange(customized.ID, "conflict") {
		t.Fatalf("preview did not distinguish the unchanged and customized inherited views: %+v", changes)
	}
	applied, err := repo.Definition.ApplyTemplateUpgrade(ctx, definitionActorForTest(owner), template.ID, configmodel.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if len(applied.Projects) != 1 || applied.Projects[0].Status != "drafted" {
		t.Fatalf("view conflict should leave a draft for confirmation: %+v", applied)
	}
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	confirmation, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	if !confirmation.CanPublish {
		t.Fatalf("upgrade could not publish after accepting default conflict resolution: %+v", confirmation)
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, PreviewHash: confirmation.PreviewHash,
	})
	must(t, err)
	for _, expected := range []viewsmodel.SavedView{local, customized} {
		actual, err := readTemplateView(ctx, repo, testSubject(owner), project.ID, expected.ID)
		must(t, err)
		expectedInput := expected.ViewInput
		if !reflect.DeepEqual(actual.ViewInput, expectedInput) || actual.SettingsRevision != expected.SettingsRevision {
			t.Fatalf("upgrade changed the retained view %s: got %+v, want %+v", expected.ID, actual.ViewInput, expectedInput)
		}
	}
	_, err = readTemplateView(ctx, repo, testSubject(owner), project.ID, obsolete.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", obsolete.ID, "")
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", customized.ID, customized.Name)
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", local.ID, local.Name)
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", renamed.ID, replacement.Name)
	inherited, err = readTemplateViews(ctx, repo, testSubject(owner), project.ID)
	must(t, err)
	added := getInherited(addition.Name)
	assertCatalogSearchTitle(t, db, owner.TenantID, project.ID, "view", added.ID, added.Name)
	recycled, err := repo.Views.ViewRecycleBin(ctx, viewActor(owner), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(recycled.Items) != 1 || recycled.Items[0].ID != obsolete.ID {
		t.Fatalf("upgrade should recycle only the unchanged removed template view: %+v", recycled.Items)
	}
}
