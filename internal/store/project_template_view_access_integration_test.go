package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectTemplateViewAccessIsolationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "视图授权模板隔离")
	must(t, err)
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "只授予本项目的视图协作组", MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1, Types: []store.ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求"}},
	})
	template, err := createTemplateFromDefinition(ctx, repo, admin, store.CreateTemplateInput{
		Name: "可升级共享视图模板", SpaceID: space.ID, DraftOnly: true}, release.Revision)
	must(t, err)
	makeView := func(id, name string) store.ProjectTemplateSharedView {
		return store.ProjectTemplateSharedView{SourceID: id, ViewInput: store.ViewInput{
			Name: name, TypeID: "request", Mode: "list", Visibility: "shared",
		}}
	}
	restrictedName, delegatedName, plainName := "限制范围视图", "已授权协作视图", "普通共享视图"
	groupedName := "只授予用户组的共享视图"
	views := []store.ProjectTemplateSharedView{
		makeView("restricted-view", restrictedName), makeView("delegated-view", delegatedName), makeView("plain-view", plainName),
		makeView("grouped-view", groupedName),
	}
	modules := []store.Module{{ID: "requests", Name: "需求入口", TypeID: "request", DefaultViewID: "restricted-view"}}
	draftRevision := templateDraftRevision(t, repo, admin, template.ID)
	publish := func(views []store.ProjectTemplateSharedView, modules []store.Module) store.ProjectTemplateRelease {
		t.Helper()
		draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: draftRevision, Name: template.Name, SharedViews: &views, Modules: &modules,
		})
		must(t, err)
		draftRevision = draft.DraftRevision
		result, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draftRevision})
		must(t, err)
		return result
	}
	first := publish(views, modules)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "来源模板已实例化", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
	must(t, err)
	viewByName := func(projectID, name string) store.SavedView {
		t.Helper()
		items, err := viewsReader.Views(ctx, admin, projectID)
		must(t, err)
		for _, view := range items {
			if view.Name == name {
				return view
			}
		}
		t.Fatalf("missing view %q: %+v", name, items)
		return store.SavedView{}
	}
	restricted := viewByName(project.ID, restrictedName)
	delegated := viewByName(project.ID, delegatedName)
	_ = viewByName(project.ID, plainName)
	grouped := viewByName(project.ID, groupedName)
	applyAccess := func(view store.SavedView, settings store.ViewAccessSettings) store.ViewAccessInput {
		t.Helper()
		current, err := viewsServiceForTest(repo).ProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID)
		must(t, err)
		result, err := viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID, store.ViewAccessInput{
			Revision: current.Revision, ViewAccessSettings: settings,
		})
		must(t, err)
		return result
	}
	_ = applyAccess(restricted, store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{}})
	editorGrant := store.ViewAccessGrant{MemberID: member.MemberID, Role: "collaborator"}
	_ = applyAccess(delegated, store.ViewAccessSettings{Mode: "project", Grants: []store.ViewAccessGrant{editorGrant}})
	groupGrant := store.ViewAccessGroupGrant{GroupID: group.ID, Role: "collaborator"}
	_ = applyAccess(grouped, store.ViewAccessSettings{
		Mode: "project", Grants: []store.ViewAccessGrant{}, GroupGrants: []store.ViewAccessGroupGrant{groupGrant},
	})
	_, err = viewsReader.View(ctx, member, project.ID, restricted.ID)
	requireStatus(t, err, http.StatusNotFound)
	groupRights, err := viewsReader.View(ctx, member, project.ID, grouped.ID)
	must(t, err)
	if !groupRights.CanEdit || groupRights.CanDelete || groupRights.CanManageAccess {
		t.Fatalf("project-wide view did not apply its group-only collaboration grant: %+v", groupRights)
	}

	capture, err := definitionServiceForTest(repo).PreviewProjectTemplateCapture(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	raw, err := json.Marshal(capture)
	must(t, err)
	for _, private := range []string{restricted.ID, restrictedName, member.MemberID, group.ID, "collaborator"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("capture leaked project-local access metadata: %s", private)
		}
	}
	if len(capture.SharedViews) != 3 || capture.Configuration.Modules[0].DefaultViewID != "" {
		t.Fatalf("capture discarded portable settings or retained restricted defaults: %+v", capture)
	}
	for _, projectView := range []store.SavedView{delegated, grouped} {
		if !slices.ContainsFunc(capture.SharedViews, func(view store.ProjectTemplateSharedView) bool {
			return view.SourceID == projectView.ID && view.Name == projectView.Name && view.Access == nil
		}) {
			t.Fatalf("capture discarded portable settings of a project-wide view: %+v", capture.SharedViews)
		}
	}
	capturedTemplate, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "来源权限已移除的副本", ProjectID: project.ID, DraftOnly: true, CapturePreviewHash: capture.PreviewHash,
	})
	must(t, err)
	capturedDraft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(admin), capturedTemplate.ID)
	must(t, err)
	capturedRelease, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), capturedTemplate.ID, store.PublishProjectTemplateDraftInput{DraftRevision: capturedDraft.DraftRevision})
	must(t, err)
	copyProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "使用可复用设置的新项目", SpaceID: space.ID, TemplateID: capturedTemplate.ID, TemplateRevision: capturedRelease.Revision,
	})
	must(t, err)
	for _, projectView := range []store.SavedView{delegated, grouped} {
		copied := viewByName(copyProject.ID, projectView.Name)
		copiedAccess, err := viewsServiceForTest(repo).ProjectViewAccess(ctx, viewsActorForTest(admin), copyProject.ID, copied.ID)
		must(t, err)
		if copied.ID == projectView.ID || copiedAccess.Mode != "project" || len(copiedAccess.Grants) != 0 || len(copiedAccess.GroupGrants) != 0 {
			t.Fatalf("copied project inherited origin view permissions: %+v", copiedAccess)
		}
	}

}
