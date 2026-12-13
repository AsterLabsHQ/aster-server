package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTemplateViewAccessIsolationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "视图授权模板隔离")
	must(t, err)
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "只授予本项目的视图协作组", MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	template, err := saveNamedTemplateFixture(ctx, repo, admin, configmodel.CreateTemplateInput{
		Name: "可升级共享视图模板", SpaceID: space.ID,
	}, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求"}},
	})
	must(t, err)
	makeView := func(id, name string) configmodel.ProjectTemplateSharedView {
		return configmodel.ProjectTemplateSharedView{SourceID: id, ViewInput: configmodel.ViewInput{
			Name: name, TypeID: "request", Mode: "list", Visibility: "shared",
		}}
	}
	restrictedName, delegatedName, plainName := "限制范围视图", "已授权协作视图", "普通共享视图"
	groupedName := "只授予用户组的共享视图"
	views := []configmodel.ProjectTemplateSharedView{
		makeView("restricted-view", restrictedName), makeView("delegated-view", delegatedName), makeView("plain-view", plainName),
		makeView("grouped-view", groupedName),
	}
	modules := []configmodel.Module{{ID: "requests", Name: "需求入口", TypeID: "request", DefaultViewID: "restricted-view"}}
	draftRevision := template.DraftRevision
	publish := func(views []configmodel.ProjectTemplateSharedView, modules []configmodel.Module) configmodel.ProjectTemplateRelease {
		t.Helper()
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: draftRevision, Name: template.Name, SharedViews: &views, Modules: &modules,
		})
		must(t, err)
		draftRevision = draft.DraftRevision
		result, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draftRevision})
		must(t, err)
		return result
	}
	first := publish(views, modules)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "来源模板已实例化", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
	must(t, err)
	viewByName := func(projectID, name string) viewsmodel.SavedView {
		t.Helper()
		items, err := readTemplateViews(ctx, repo, testSubject(admin), projectID)
		must(t, err)
		for _, view := range items {
			if view.Name == name {
				return view
			}
		}
		t.Fatalf("missing view %q: %+v", name, items)
		return viewsmodel.SavedView{}
	}
	restricted := viewByName(project.ID, restrictedName)
	delegated := viewByName(project.ID, delegatedName)
	_ = viewByName(project.ID, plainName)
	grouped := viewByName(project.ID, groupedName)
	applyAccess := func(view viewsmodel.SavedView, settings viewsmodel.ViewAccessSettings) viewsmodel.ViewAccessInput {
		t.Helper()
		current, err := repo.Views.ProjectViewAccess(ctx, viewActor(admin), project.ID, view.ID)
		must(t, err)
		result, err := repo.Views.UpdateProjectViewAccess(ctx, viewActor(admin), project.ID, view.ID, viewsmodel.ViewAccessInput{
			Revision: current.Revision, ViewAccessSettings: settings,
		})
		must(t, err)
		return result
	}
	_ = applyAccess(restricted, viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{}})
	editorGrant := viewsmodel.ViewAccessGrant{MemberID: member.MemberID, Role: "collaborator"}
	_ = applyAccess(delegated, viewsmodel.ViewAccessSettings{Mode: "project", Grants: []viewsmodel.ViewAccessGrant{editorGrant}})
	groupGrant := viewsmodel.ViewAccessGroupGrant{GroupID: group.ID, Role: "collaborator"}
	_ = applyAccess(grouped, viewsmodel.ViewAccessSettings{
		Mode: "project", Grants: []viewsmodel.ViewAccessGrant{}, GroupGrants: []viewsmodel.ViewAccessGroupGrant{groupGrant},
	})
	_, err = readTemplateView(ctx, repo, testSubject(member), project.ID, restricted.ID)
	requireStatus(t, err, http.StatusNotFound)
	groupRights, err := readTemplateView(ctx, repo, testSubject(member), project.ID, grouped.ID)
	must(t, err)
	if !groupRights.CanEdit || groupRights.CanDelete || groupRights.CanManageAccess {
		t.Fatalf("project-wide view did not apply its group-only collaboration grant: %+v", groupRights)
	}

	capture, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(admin), project.ID)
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
	for _, projectView := range []viewsmodel.SavedView{delegated, grouped} {
		if !slices.ContainsFunc(capture.SharedViews, func(view configmodel.ProjectTemplateSharedView) bool {
			return view.SourceID == projectView.ID && view.Name == projectView.Name && view.Access == nil
		}) {
			t.Fatalf("capture discarded portable settings of a project-wide view: %+v", capture.SharedViews)
		}
	}
	capturedTemplate, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "来源权限已移除的副本", ProjectID: project.ID, DraftOnly: true, CapturePreviewHash: capture.PreviewHash,
	})
	must(t, err)
	capturedDraft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), capturedTemplate.ID)
	must(t, err)
	capturedRelease, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), capturedTemplate.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: capturedDraft.DraftRevision})
	must(t, err)
	copyProject, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "使用可复用设置的新项目", SpaceID: space.ID, TemplateID: capturedTemplate.ID, TemplateRevision: capturedRelease.Revision,
	})
	must(t, err)
	for _, projectView := range []viewsmodel.SavedView{delegated, grouped} {
		copied := viewByName(copyProject.ID, projectView.Name)
		copiedAccess, err := repo.Views.ProjectViewAccess(ctx, viewActor(admin), copyProject.ID, copied.ID)
		must(t, err)
		if copied.ID == projectView.ID || copiedAccess.Mode != "project" || len(copiedAccess.Grants) != 0 || len(copiedAccess.GroupGrants) != 0 {
			t.Fatalf("copied project inherited origin view permissions: %+v", copiedAccess)
		}
	}

}
