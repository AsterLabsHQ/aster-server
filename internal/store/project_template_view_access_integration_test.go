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
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.CreateSpace(ctx, admin, "视图授权模板隔离")
	must(t, err)
	group, err := repo.CreateTenantPermissionGroup(ctx, admin, store.CreateTenantPermissionGroupInput{
		Name: "只授予本项目的视图协作组", MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	release := publishAccessPolicyRelease(t, repo, admin, space.ID, store.SpaceConfiguration{
		Revision: 1, Types: []store.SpaceType{{ID: "request", Key: "request", Name: "需求"}},
	})
	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		Name: "可升级共享视图模板", SpaceID: space.ID, SpaceReleaseRevision: release.Revision, DraftOnly: true,
	})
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
	draftRevision := int64(1)
	publish := func(views []store.ProjectTemplateSharedView, modules []store.Module) store.ProjectTemplateRelease {
		t.Helper()
		draft, err := repo.SaveTemplateDraft(ctx, admin, template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: draftRevision, Name: template.Name, SharedViews: &views, Modules: &modules,
		})
		must(t, err)
		draftRevision = draft.DraftRevision
		result, err := repo.PublishTemplateDraft(ctx, admin, template.ID, draftRevision)
		must(t, err)
		return result
	}
	first := publish(views, modules)
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
		Name: "来源模板已实例化", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, member.MemberID, "viewer")
	must(t, err)
	viewByName := func(projectID, name string) store.SavedView {
		t.Helper()
		items, err := repo.Views(ctx, admin, projectID)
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
	plain := viewByName(project.ID, plainName)
	grouped := viewByName(project.ID, groupedName)
	applyAccess := func(view store.SavedView, settings store.ViewAccessSettings) store.ViewAccessInput {
		t.Helper()
		result, err := repo.UpdateProjectViewAccess(ctx, admin, project.ID, view.ID, store.ViewAccessInput{
			Revision: view.Revision, ViewAccessSettings: settings,
		})
		must(t, err)
		return result
	}
	restrictedAccess := applyAccess(restricted, store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{}})
	editorGrant := store.ViewAccessGrant{MemberID: member.MemberID, Role: "collaborator"}
	delegatedAccess := applyAccess(delegated, store.ViewAccessSettings{Mode: "project", Grants: []store.ViewAccessGrant{editorGrant}})
	groupGrant := store.ViewAccessGroupGrant{GroupID: group.ID, Role: "collaborator"}
	groupedAccess := applyAccess(grouped, store.ViewAccessSettings{
		Mode: "project", Grants: []store.ViewAccessGrant{}, GroupGrants: []store.ViewAccessGroupGrant{groupGrant},
	})
	_, err = repo.View(ctx, member, project.ID, restricted.ID)
	requireStatus(t, err, http.StatusNotFound)
	groupRights, err := repo.View(ctx, member, project.ID, grouped.ID)
	must(t, err)
	if !groupRights.CanEdit || groupRights.CanDelete || groupRights.CanManageAccess {
		t.Fatalf("project-wide view did not apply its group-only collaboration grant: %+v", groupRights)
	}

	capture, err := repo.PreviewProjectTemplateCapture(ctx, admin, project.ID, true)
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
	capturedTemplate, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		Name: "来源权限已移除的副本", ProjectID: project.ID, IndependentDefinitions: true, DraftOnly: true, CapturePreviewHash: capture.PreviewHash,
	})
	must(t, err)
	capturedDraft, err := repo.TemplateDraft(ctx, admin, capturedTemplate.ID)
	must(t, err)
	capturedRelease, err := repo.PublishTemplateDraft(ctx, admin, capturedTemplate.ID, capturedDraft.DraftRevision)
	must(t, err)
	copyProject, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
		Name: "使用可复用设置的新项目", SpaceID: space.ID, TemplateID: capturedTemplate.ID, TemplateRevision: capturedRelease.Revision,
	})
	must(t, err)
	for _, projectView := range []store.SavedView{delegated, grouped} {
		copied := viewByName(copyProject.ID, projectView.Name)
		copiedAccess, err := repo.ProjectViewAccess(ctx, admin, copyProject.ID, copied.ID)
		must(t, err)
		if copied.ID == projectView.ID || copiedAccess.Mode != "project" || len(copiedAccess.Grants) != 0 || len(copiedAccess.GroupGrants) != 0 {
			t.Fatalf("copied project inherited origin view permissions: %+v", copiedAccess)
		}
	}

	upgrade := func(templateRevision, projectRevision int64) (store.ProjectConfig, store.ProjectTemplateUpgradePreview) {
		t.Helper()
		input := store.ProjectTemplateUpgradeInput{
			ExpectedRevision: projectRevision, TemplateRevision: templateRevision, Sections: []string{"sharedViews"},
		}
		preview, err := repo.PreviewProjectTemplateUpgrade(ctx, admin, project.ID, input)
		must(t, err)
		requireTemplateUpgradeReady(t, preview)
		result, err := repo.ApplyProjectTemplateUpgrade(ctx, admin, project.ID, input, preview.PreviewHash)
		must(t, err)
		return result, preview
	}
	views[0].Name, views[1].Name = "模板更新限制范围视图名称", "模板更新协作视图名称"
	views[3].Name = "模板更新用户组视图名称"
	second := publish(views, modules)
	config, _ := upgrade(second.Revision, 1)
	for _, item := range []struct {
		id, name string
		access   store.ViewAccessInput
	}{{restricted.ID, views[0].Name, restrictedAccess}, {delegated.ID, views[1].Name, delegatedAccess}, {grouped.ID, views[3].Name, groupedAccess}} {
		current := projectUpgradeView(t, repo, admin, project.ID, item.id)
		access, err := repo.ProjectViewAccess(ctx, admin, project.ID, item.id)
		must(t, err)
		if current.Name != item.name || access.Revision != item.access.Revision+1 ||
			access.Mode != item.access.Mode || !slices.Equal(access.Grants, item.access.Grants) || !slices.Equal(access.GroupGrants, item.access.GroupGrants) {
			t.Fatalf("applying view settings modified its project-owned access: view=%+v access=%+v", current, access)
		}
	}
	modules[0].DefaultViewID = ""
	third := publish([]store.ProjectTemplateSharedView{}, modules)
	_, removals := upgrade(third.Revision, config.Revision)
	for id, expected := range map[string]string{restricted.ID: "preserve", delegated.ID: "preserve", grouped.ID: "preserve", plain.ID: "remove"} {
		if !slices.ContainsFunc(removals.Changes, func(change store.ProjectTemplateUpgradeChange) bool {
			return change.Section == "sharedViews" && change.ID == id && change.Action == expected
		}) {
			t.Fatalf("view removal plan did not distinguish local access ownership: %+v", removals.Changes)
		}
	}
	remainingRestricted, err := repo.ProjectViewAccess(ctx, admin, project.ID, restricted.ID)
	must(t, err)
	remainingDelegated, err := repo.ProjectViewAccess(ctx, admin, project.ID, delegated.ID)
	must(t, err)
	remainingGrouped, err := repo.ProjectViewAccess(ctx, admin, project.ID, grouped.ID)
	must(t, err)
	if remainingRestricted.Mode != "restricted" || remainingRestricted.Revision != restrictedAccess.Revision+1 ||
		remainingDelegated.Mode != "project" || remainingDelegated.Revision != delegatedAccess.Revision+1 ||
		!slices.Equal(remainingDelegated.Grants, []store.ViewAccessGrant{editorGrant}) ||
		remainingGrouped.Mode != "project" || remainingGrouped.Revision != groupedAccess.Revision+1 ||
		len(remainingGrouped.Grants) != 0 || !slices.Equal(remainingGrouped.GroupGrants, []store.ViewAccessGroupGrant{groupGrant}) {
		t.Fatalf("removing the template view deleted local access: restricted=%+v delegated=%+v grouped=%+v", remainingRestricted, remainingDelegated, remainingGrouped)
	}
	groupRights, err = repo.View(ctx, member, project.ID, grouped.ID)
	must(t, err)
	if !groupRights.CanEdit {
		t.Fatalf("removing the template view invalidated project-owned group access: %+v", groupRights)
	}
	_, err = repo.View(ctx, admin, project.ID, plain.ID)
	requireStatus(t, err, http.StatusNotFound)
}
