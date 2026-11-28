package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

const migratedTemplateID = "legacy-pre-lifecycle-template"

func seedPreLifecycleProjectTemplate(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	_, err := db.ExecContext(ctx, `INSERT INTO project_templates (tenant_id,id,name,description,created_by,snapshot)
		VALUES ('legacy',$1,'升级前模板','保留原有配置','owner',
		'{"revision":1,"types":[{"id":"legacy-entry","key":"legacy-entry","name":"历史事项","fields":[]}],"relations":[],
		  "sharedViews":[{"name":"旧共享视图","visibility":"shared","mode":"list","typeId":"legacy-entry","columns":[]}]}'::jsonb)`, migratedTemplateID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO audit_events
		(id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,resource_revision,details)
		VALUES ('legacy-template-audit','legacy','legacy-project','owner','legacy-template','project.template_created','project_template',$1,1,'{}')`, migratedTemplateID)
	must(t, err)
}

func exerciseMigratedProjectTemplate(t *testing.T, repo *store.Store, owner, editor, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	versions, err := repo.TemplateReleases(ctx, editor, migratedTemplateID)
	must(t, err)
	if len(versions) != 1 || versions[0].ID != migratedTemplateID || versions[0].Revision != 1 || versions[0].Name != "升级前模板" {
		t.Fatalf("migration did not expose the original version: %+v", versions)
	}
	release, err := repo.TemplateRelease(ctx, editor, migratedTemplateID, 1)
	must(t, err)
	if release.Description != "保留原有配置" || release.SpaceID != "" || len(release.Configuration.Types) != 1 || release.Configuration.Types[0].ID != "legacy-entry" {
		t.Fatalf("migration did not preserve the legacy project snapshot: %+v", release)
	}
	legacyModules := []store.Module{{ID: "legacy-entry", TypeID: "legacy-entry", Name: "历史事项"}}
	if !reflect.DeepEqual(release.Configuration.Modules, legacyModules) || len(release.SharedViews) != 1 || release.SharedViews[0].SourceID == "" {
		t.Fatalf("legacy preview did not restore its original navigation and view: %+v", release)
	}
	_, err = repo.TemplateRelease(ctx, foreign, migratedTemplateID, 1)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.TemplateDraft(ctx, editor, migratedTemplateID)
	requireSpaceError(t, err, http.StatusForbidden, "template_admin_required")
	draft, err := repo.TemplateDraft(ctx, owner, migratedTemplateID)
	must(t, err)
	if draft.DraftRevision != 1 || draft.ProjectID != "legacy-project" {
		t.Fatalf("migration did not recover the draft source from original audit: %+v", draft)
	}
	project, err := repo.CreateProject(ctx, editor, store.CreateProjectInput{Name: "迁移版本复用", TemplateID: migratedTemplateID, TemplateRevision: 1})
	must(t, err)
	config, err := repo.Config(ctx, editor, project.ID)
	must(t, err)
	if project.TemplateID != migratedTemplateID || project.TemplateRevision != 1 || config.SpaceReleaseRevision != 0 || len(config.Types) != 1 || config.Types[0].ID != "legacy-entry" {
		t.Fatalf("explicit version was not usable after migration: project=%+v config=%+v", project, config)
	}
	views, err := repo.Views(ctx, editor, project.ID)
	must(t, err)
	if !reflect.DeepEqual(config.Modules, legacyModules) || len(views) != 1 || views[0].Name != "旧共享视图" || views[0].Columns == nil || len(*views[0].Columns) != 0 {
		t.Fatalf("instantiation did not preserve legacy modules and shared view: modules=%+v views=%+v", config.Modules, views)
	}
	listed, err := repo.Templates(ctx, owner)
	must(t, err)
	if !slices.ContainsFunc(listed, func(template store.Template) bool { return template.ID == migratedTemplateID && template.Revision == 1 }) {
		t.Fatalf("backfilled version missing from the catalog: %+v", listed)
	}
}

func exerciseProjectTemplateLifecycle(t *testing.T, db *sql.DB, repo *store.Store, owner, spaceMember, spaceAdminOnly, projectOnly, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, owner, "模板生命周期")
	must(t, err)
	configuration := sampleSpaceConfiguration()
	configuration.Revision = 1
	configuration.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	configuration.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"内部验证默认内容"`)
	v1 := publishAccessPolicyRelease(t, repo, owner, space.ID, configuration)
	newSource := func(name string, release int64, moduleName string) (store.Project, store.ProjectConfig, store.SavedView) {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID, SpaceReleaseRevision: release})
		must(t, err)
		_, err = repo.SetProjectMember(ctx, owner, project.ID, spaceMember.MemberID, "admin")
		must(t, err)
		_, err = repo.SetProjectMember(ctx, owner, project.ID, projectOnly.MemberID, "admin")
		must(t, err)
		view, err := repo.CreateView(ctx, owner, project.ID, store.ViewInput{Name: moduleName, TypeID: "bug", Mode: "list", Visibility: "shared"})
		must(t, err)
		_, err = repo.CreateView(ctx, owner, project.ID, store.ViewInput{Name: "个人视图", TypeID: "bug", Mode: "list", Visibility: "private"})
		must(t, err)
		config, err := repo.Config(ctx, owner, project.ID)
		must(t, err)
		config.Modules = []store.Module{{ID: "bugs", TypeID: "bug", Name: moduleName, DefaultViewID: view.ID}}
		config, err = repo.PublishConfig(ctx, owner, project.ID, config)
		must(t, err)
		_, err = repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "不应复制的实例",
			AssigneeIDs: []string{spaceMember.MemberID}, RoleAssignments: map[string][]string{"qa": {spaceMember.MemberID}}}, "")
		must(t, err)
		return project, config, view
	}
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, spaceMember.MemberID, "member")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, spaceAdminOnly.MemberID, "admin")
	must(t, err)
	firstSource, sourceConfig, firstView := newSource("首版来源", v1.Revision, "首版模块")
	input := store.CreateTemplateInput{ProjectID: firstSource.ID, Name: "未发布模板", Description: "第一版草稿", DraftOnly: true}
	_, err = repo.CreateTemplate(ctx, spaceMember, input)
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.CreateTemplate(ctx, projectOnly, input)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	template, err := repo.CreateTemplate(ctx, owner, input)
	must(t, err)
	if template.ID == "" || template.Revision != 0 || template.SpaceID != space.ID {
		t.Fatalf("draft creation did not allocate an unpublished template: %+v", template)
	}
	draft, err := repo.TemplateDraft(ctx, owner, template.ID)
	must(t, err)
	if draft.DraftRevision != 1 || draft.ProjectID != firstSource.ID || len(draft.Configuration.Modules) != 1 || draft.Configuration.Modules[0].Name != "首版模块" {
		t.Fatalf("initial draft does not match the source capture: %+v", draft)
	}
	_, err = repo.TemplateDraft(ctx, spaceMember, template.ID)
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	for _, actor := range []store.Principal{owner, spaceAdminOnly, spaceMember, foreign} {
		drafts, err := repo.TemplateDrafts(ctx, actor)
		must(t, err)
		visible := slices.ContainsFunc(drafts, func(item store.ProjectTemplateDraftSummary) bool {
			return item.ID == template.ID && item.DraftRevision == 1 && item.ProjectID == firstSource.ID
		})
		if visible != (actor == owner || actor == spaceAdminOnly) {
			t.Fatalf("incorrect draft catalog scope for %+v: %+v", actor, drafts)
		}
	}
	assertListed := func(actor store.Principal, revision int64, name string) {
		t.Helper()
		catalog, err := repo.Templates(ctx, actor)
		must(t, err)
		index := slices.IndexFunc(catalog, func(item store.Template) bool { return item.ID == template.ID })
		if revision == 0 && index == -1 {
			return
		}
		if revision == 0 || index == -1 || catalog[index].Revision != revision || catalog[index].Name != name {
			t.Fatalf("catalog does not expose expected published version %d for %s: %+v", revision, actor.MemberID, catalog)
		}
	}
	assertListed(owner, 0, "")
	assertListed(spaceMember, 0, "")
	_, err = repo.TemplateRelease(ctx, owner, template.ID, 1)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "未发布不能建项", SpaceID: space.ID, TemplateID: template.ID})
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	sourceConfig.Modules[0].Name = "来源草稿之后变动"
	_, err = repo.PublishConfig(ctx, owner, firstSource.ID, sourceConfig)
	must(t, err)
	draft, err = repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: "模板第一版", Description: "固定首版来源",
	})
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision-1)
	requireSpaceError(t, err, http.StatusConflict, "stale_template_draft")
	first, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	if first.ID != template.ID || first.Revision != 1 || first.SpaceReleaseRevision != v1.Revision || first.PublishedAt.IsZero() ||
		len(first.Configuration.Modules) != 1 || first.Configuration.Modules[0].Name != "首版模块" || len(first.SharedViews) != 1 || first.SharedViews[0].Name != firstView.Name {
		t.Fatalf("publish re-read the source or lost the captured config: %+v", first)
	}
	assertListed(spaceMember, 1, first.Name)
	viewerPreview, err := repo.TemplateRelease(ctx, spaceMember, template.ID, first.Revision)
	must(t, err)
	if viewerPreview.SpaceConfiguration == nil || viewerPreview.SpaceConfiguration.Types[0].FieldBindings[1].DefaultValue != nil ||
		first.SpaceConfiguration == nil || first.SpaceConfiguration.Types[0].FieldBindings[1].DefaultValue == nil {
		t.Fatal("managed preview did not apply restricted default visibility")
	}
	_, err = repo.TemplateRelease(ctx, projectOnly, template.ID, first.Revision)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.TemplateRelease(ctx, foreign, template.ID, first.Revision)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.CreateProject(ctx, spaceMember, store.CreateProjectInput{Name: "仅空间成员不能建项", SpaceID: space.ID, TemplateID: template.ID})
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")

	latestRequest := store.CreateProjectInput{Name: "发布当时采用首版", SpaceID: space.ID, TemplateID: template.ID, IdempotencyKey: "template-lifecycle-v1"}
	create := func(input store.CreateProjectInput) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, input)
		must(t, err)
		return project
	}
	oldProject := create(latestRequest)
	configuration, err = repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	configuration.Types[0].Name = "第二版缺陷"
	v2 := publishAccessPolicyRelease(t, repo, owner, space.ID, configuration)
	secondSource, _, secondView := newSource("其次来源", v2.Revision, "第二版模块")
	wrongSpaceProject := create(store.CreateProjectInput{Name: "不同项目空间"})
	secondDraftInput := store.SaveProjectTemplateDraftInput{DraftRevision: draft.DraftRevision, Name: "模板第二版", Description: "同空间重新捕获", ProjectID: wrongSpaceProject.ID}
	_, err = repo.SaveTemplateDraft(ctx, owner, template.ID, secondDraftInput)
	requireSpaceError(t, err, http.StatusBadRequest, "template_source_scope_mismatch")
	secondDraftInput.ProjectID = secondSource.ID
	nextDraft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, secondDraftInput)
	must(t, err)
	if nextDraft.DraftRevision != draft.DraftRevision+1 || nextDraft.ProjectID != secondSource.ID || nextDraft.Revision != 1 ||
		len(nextDraft.Configuration.Modules) != 1 || nextDraft.Configuration.Modules[0].Name != "第二版模块" {
		t.Fatalf("recapture did not preserve the stable identity and updated draft: %+v", nextDraft)
	}
	assertListed(owner, 1, first.Name)
	_, err = repo.PublishTemplateDraft(ctx, spaceAdminOnly, template.ID, nextDraft.DraftRevision)
	requireSpaceError(t, err, http.StatusNotFound, "project_not_found")

	type publication struct {
		release store.ProjectTemplateRelease
		err     error
	}
	start := make(chan struct{})
	publications := make(chan publication, 2)
	for range 2 {
		go func() {
			<-start
			release, err := repo.PublishTemplateDraft(ctx, owner, template.ID, nextDraft.DraftRevision)
			publications <- publication{release, err}
		}()
	}
	staleSave := make(chan error, 1)
	go func() {
		<-start
		_, err := repo.SaveTemplateDraft(ctx, owner, template.ID, secondDraftInput)
		staleSave <- err
	}()
	close(start)
	firstCall, secondCall, staleErr := <-publications, <-publications, <-staleSave
	must(t, firstCall.err)
	must(t, secondCall.err)
	requireSpaceError(t, staleErr, http.StatusConflict, "stale_template_draft")
	second := firstCall.release
	if !reflect.DeepEqual(second, secondCall.release) || second.ID != template.ID || second.Revision != 2 || second.SpaceReleaseRevision != v2.Revision ||
		len(second.SharedViews) != 1 || second.SharedViews[0].Name != secondView.Name {
		t.Fatalf("concurrent publication changed immutable results: %+v / %+v", firstCall, secondCall)
	}
	replayFirst, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	if !reflect.DeepEqual(first, replayFirst) {
		t.Fatalf("old publication replay changed after newer drafts: %+v / %+v", first, replayFirst)
	}
	assertListed(owner, 2, second.Name)
	versions, err := repo.TemplateReleases(ctx, spaceMember, template.ID)
	must(t, err)
	if len(versions) != 2 || versions[0].Revision != 2 || versions[1].Revision != 1 {
		t.Fatalf("template versions are not stable/latest first: %+v", versions)
	}
	firstAgain, err := repo.TemplateRelease(ctx, owner, template.ID, 1)
	must(t, err)
	if !reflect.DeepEqual(first, firstAgain) {
		t.Fatalf("older preview changed after the recapture: %+v / %+v", first, firstAgain)
	}
	var audit, outbox int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND resource_id=$2 AND event_type='project.template_published'),
		(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND payload #>> '{resource,id}'=$2 AND event_type='project.template_published')`,
		owner.TenantID, template.ID).Scan(&audit, &outbox))
	if audit != 2 || outbox != 2 {
		t.Fatalf("publication or retry wrote duplicate or missing events: audit=%d outbox=%d", audit, outbox)
	}

	if replay := create(latestRequest); replay != oldProject {
		t.Fatalf("idempotent create switched to the newer template release: %+v / %+v", oldProject, replay)
	}
	explicitConflict := latestRequest
	explicitConflict.TemplateRevision = 1
	_, err = repo.CreateProject(ctx, owner, explicitConflict)
	requireSpaceError(t, err, http.StatusConflict, "idempotency_conflict")
	_, err = repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "找不到历史版本", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: 99})
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	explicit := create(store.CreateProjectInput{Name: "仍可选择首版", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: 1})
	latest := create(store.CreateProjectInput{Name: "最新第二版", SpaceID: space.ID, TemplateID: template.ID})
	projects, err := repo.Projects(ctx, owner)
	must(t, err)
	for _, clone := range []struct {
		project      store.Project
		version      int64
		spaceVersion int64
		module       string
		originalView string
	}{
		{oldProject, 1, v1.Revision, "首版模块", firstView.ID}, {explicit, 1, v1.Revision, "首版模块", firstView.ID},
		{latest, 2, v2.Revision, "第二版模块", secondView.ID},
	} {
		if clone.project.TemplateID != template.ID || clone.project.TemplateRevision != clone.version || !slices.Contains(projects, clone.project) {
			t.Fatalf("project lost template provenance: %+v", clone.project)
		}
		workspace, err := repo.Workspace(ctx, owner, clone.project.ID)
		must(t, err)
		if workspace.Project.TemplateID != template.ID || workspace.Project.TemplateRevision != clone.version || workspace.SpaceRelease == nil ||
			workspace.SpaceRelease.Revision != clone.spaceVersion || len(workspace.Modules) != 1 || workspace.Modules[0].Name != clone.module ||
			len(workspace.Records) != 0 || len(workspace.Links) != 0 || len(workspace.Members) != 1 || workspace.Members[0].ID != owner.MemberID {
			t.Fatalf("clone did not use its isolated scope/version: %+v", workspace)
		}
		views, err := repo.Views(ctx, owner, clone.project.ID)
		must(t, err)
		if len(views) != 1 || views[0].ID == clone.originalView || views[0].ID != workspace.Modules[0].DefaultViewID {
			t.Fatalf("a release lost or reused a project-local view: %+v", views)
		}
		var created int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
			AND event_type='project.created' AND payload #>> '{data,templateId}'=$3 AND (payload #>> '{data,templateRevision}')::bigint=$4`,
			owner.TenantID, clone.project.ID, template.ID, clone.version).Scan(&created))
		if created != 1 {
			t.Fatalf("wrong creation event provenance for %+v: %d", clone.project, created)
		}
	}
	must(t, repo.RemoveSpaceMember(ctx, owner, space.ID, spaceMember.MemberID))
	assertListed(spaceMember, 0, "")
	_, err = repo.TemplateRelease(ctx, spaceMember, template.ID, 1)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.TemplateDraft(ctx, spaceMember, template.ID)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
}
