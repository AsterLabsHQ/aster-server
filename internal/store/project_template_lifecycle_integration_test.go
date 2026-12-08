package store_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
)

func exerciseProjectTemplateLifecycle(t *testing.T, db *sql.DB, repo *store.Store, owner, spaceMember, spaceAdminOnly, projectOnly, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "模板生命周期")
	must(t, err)
	configuration := sampleProjectDefinition()
	configuration.Revision = 1
	configuration.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	configuration.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"内部验证默认内容"`)
	v1 := publishDefinitionFixture(t, repo, owner, space.ID, configuration)
	newSource := func(name string, release int64, moduleName string) (store.Project, store.ProjectConfig, store.SavedView) {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, spaceMember.MemberID, "admin")
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, projectOnly.MemberID, "admin")
		must(t, err)
		view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(owner), project.ID, store.ViewInput{Name: moduleName, TypeID: "bug", Mode: "list", Visibility: "shared"})
		must(t, err)
		_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(owner), project.ID, store.ViewInput{Name: "个人视图", TypeID: "bug", Mode: "list", Visibility: "private"})
		must(t, err)
		config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		config.Modules = []store.Module{{ID: "bugs", TypeID: "bug", Name: moduleName, DefaultViewID: view.ID}}
		config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(config))
		must(t, err)
		_, err = createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "不应复制的实例",
			AssigneeIDs: []string{spaceMember.MemberID}, RoleAssignments: map[string][]string{"qa": {spaceMember.MemberID}}}, "")
		must(t, err)
		return project, config, view
	}
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceMember.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceAdminOnly.MemberID, "admin")
	must(t, err)
	firstSource, sourceConfig, firstView := newSource("首版来源", v1.Revision, "首版模块")
	input := store.CreateTemplateInput{ProjectID: firstSource.ID, Name: "未发布模板", Description: "第一版草稿", DraftOnly: true}
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(spaceMember), input)
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(projectOnly), input)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), input)
	must(t, err)
	if template.ID == "" || template.Revision != 0 || template.SpaceID != space.ID {
		t.Fatalf("draft creation did not allocate an unpublished template: %+v", template)
	}
	for _, check := range []struct {
		statement, constraint string
	}{
		{`UPDATE project_templates SET snapshot='{}' WHERE tenant_id=$1 AND id=$2`, "project_template_definition_check"},
		{`UPDATE project_template_drafts SET snapshot='{}' WHERE tenant_id=$1 AND template_id=$2`, "project_template_draft_definition_check"},
		{`INSERT INTO project_template_revisions (tenant_id,template_id,revision,name,description,space_id,snapshot)
			SELECT tenant_id,id,1,name,description,space_id,'{}' FROM project_templates WHERE tenant_id=$1 AND id=$2`,
			"project_template_release_definition_check"},
	} {
		_, err = db.ExecContext(ctx, check.statement, owner.TenantID, template.ID)
		var violation *pgconn.PgError
		if !errors.As(err, &violation) || violation.Code != "23514" || violation.ConstraintName != check.constraint {
			t.Fatalf("missing template definition was not rejected by %s: %v", check.constraint, err)
		}
	}
	draft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(owner), template.ID)
	must(t, err)
	if draft.DraftRevision != 1 || draft.ProjectID != firstSource.ID || len(draft.Configuration.Modules) != 1 || draft.Configuration.Modules[0].Name != "首版模块" {
		t.Fatalf("initial draft does not match the source capture: %+v", draft)
	}
	_, err = definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(spaceMember), template.ID)
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	for _, actor := range []store.Principal{owner, spaceAdminOnly, spaceMember, foreign} {
		drafts, err := definitionServiceForTest(repo).TemplateDrafts(ctx, definitionActorForTest(actor))
		must(t, err)
		index := slices.IndexFunc(drafts, func(item store.ProjectTemplateDraftSummary) bool {
			return item.ID == template.ID && item.DraftRevision == 1
		})
		// Space administrators manage the draft; only source project administrators see its provenance.
		if (index >= 0) != (actor == owner || actor == spaceAdminOnly) ||
			(index >= 0 && (drafts[index].ProjectID == firstSource.ID) != (actor == owner)) {
			t.Fatalf("incorrect draft catalog scope for %+v: %+v", actor, drafts)
		}
	}
	assertListed := func(actor store.Principal, revision int64, name string) {
		t.Helper()
		catalog, err := definitionServiceForTest(repo).Templates(ctx, definitionActorForTest(actor))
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
	_, err = definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(owner), template.ID, 1)
	requireStatus(t, err, http.StatusNotFound)
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "未发布不能建项", SpaceID: space.ID, TemplateID: template.ID})
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	sourceConfig.Modules[0].Name = "来源草稿之后变动"
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), firstSource.ID, projectContent(sourceConfig))
	must(t, err)
	draft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: "模板第一版", Description: "固定首版来源",
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision - 1})
	requireSpaceError(t, err, http.StatusConflict, "stale_template_draft")
	first, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	if first.ID != template.ID || first.Revision != 1 || first.PublishedAt.IsZero() ||
		len(first.Configuration.Modules) != 1 || first.Configuration.Modules[0].Name != "首版模块" || len(first.SharedViews) != 1 || first.SharedViews[0].Name != firstView.Name {
		t.Fatalf("publish re-read the source or lost the captured config: %+v", first)
	}
	assertListed(spaceMember, 1, first.Name)
	viewerPreview, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(spaceMember), template.ID, first.Revision)
	must(t, err)
	if viewerPreview.Definition == nil || viewerPreview.Definition.Types[0].FieldBindings[1].DefaultValue != nil ||
		first.Definition == nil || first.Definition.Types[0].FieldBindings[1].DefaultValue == nil {
		t.Fatal("managed preview did not apply restricted default visibility")
	}
	_, err = definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(projectOnly), template.ID, first.Revision)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	_, err = definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(foreign), template.ID, first.Revision)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(spaceMember), store.CreateProjectInput{Name: "空间成员建项", SpaceID: space.ID, TemplateID: template.ID})
	requireSpaceError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")

	latestRequest := store.CreateProjectInput{Name: "发布当时采用首版", SpaceID: space.ID, TemplateID: template.ID, IdempotencyKey: "template-lifecycle-v1"}
	create := func(input store.CreateProjectInput) store.Project {
		t.Helper()
		project, err := createProjectInOwnSpace(repo, ctx, owner, input)
		must(t, err)
		return project
	}
	oldProject := create(latestRequest)
	configuration, err = definitionFixtureDraft(ctx, repo, owner, space.ID)
	must(t, err)
	configuration.Types[0].Name = "第二版缺陷"
	v2 := publishDefinitionFixture(t, repo, owner, space.ID, configuration)
	secondSource, _, secondView := newSource("其次来源", v2.Revision, "第二版模块")
	wrongSpaceProject := create(store.CreateProjectInput{Name: "不同项目空间"})
	secondDraftInput := store.SaveProjectTemplateDraftInput{DraftRevision: draft.DraftRevision, Name: "模板第二版", Description: "同空间重新捕获", ProjectID: wrongSpaceProject.ID}
	_, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, secondDraftInput)
	requireSpaceError(t, err, http.StatusBadRequest, "template_source_scope_mismatch")
	secondDraftInput.ProjectID = secondSource.ID
	nextDraft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, secondDraftInput)
	must(t, err)
	if nextDraft.DraftRevision != draft.DraftRevision+1 || nextDraft.ProjectID != secondSource.ID || nextDraft.Revision != 1 ||
		len(nextDraft.Configuration.Modules) != 1 || nextDraft.Configuration.Modules[0].Name != "第二版模块" {
		t.Fatalf("recapture did not preserve the stable identity and updated draft: %+v", nextDraft)
	}
	assertListed(owner, 1, first.Name)
	_, err = definitionServiceForTest(repo).DeleteProject(ctx, definitionActorForTest(owner), secondSource.ID, secondSource.LifecycleRevision)
	must(t, err)
	ready, err := definitionServiceForTest(repo).ValidateTemplateDraftPublication(ctx, definitionActorForTest(spaceAdminOnly), template.ID, nextDraft.DraftRevision)
	must(t, err)
	if !ready.CanPublish {
		t.Fatalf("source lifecycle affected publication readiness: %+v", ready)
	}

	type publication struct {
		release store.ProjectTemplateRelease
		err     error
	}
	start := make(chan struct{})
	publications := make(chan publication, 2)
	for range 2 {
		go func() {
			<-start
			release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(spaceAdminOnly), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: nextDraft.DraftRevision})
			publications <- publication{release, err}
		}()
	}
	staleSave := make(chan error, 1)
	go func() {
		<-start
		_, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, secondDraftInput)
		staleSave <- err
	}()
	close(start)
	firstCall, secondCall, staleErr := <-publications, <-publications, <-staleSave
	must(t, firstCall.err)
	must(t, secondCall.err)
	requireSpaceError(t, staleErr, http.StatusConflict, "stale_template_draft")
	second := firstCall.release
	if !reflect.DeepEqual(second, secondCall.release) || second.ID != template.ID || second.Revision != 2 ||
		len(second.SharedViews) != 1 || second.SharedViews[0].Name != secondView.Name || second.SourceProjectID != "" {
		t.Fatalf("concurrent publication changed immutable results: %+v / %+v", firstCall, secondCall)
	}
	replayFirst, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	if !reflect.DeepEqual(first, replayFirst) {
		t.Fatalf("old publication replay changed after newer drafts: %+v / %+v", first, replayFirst)
	}
	assertListed(owner, 2, second.Name)
	versions, err := definitionServiceForTest(repo).TemplateReleases(ctx, definitionActorForTest(spaceMember), template.ID)
	must(t, err)
	if len(versions) != 2 || versions[0].Revision != 2 || versions[1].Revision != 1 {
		t.Fatalf("template versions are not stable/latest first: %+v", versions)
	}
	firstAgain, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(owner), template.ID, 1)
	must(t, err)
	if !reflect.DeepEqual(first, firstAgain) {
		t.Fatalf("older preview changed after the recapture: %+v / %+v", first, firstAgain)
	}
	var audit, outbox int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM space_audit_events WHERE (tenant_id,space_id,resource_id)=($1,$2,$3) AND event_type='space.project_template_published'),
		(SELECT count(*) FROM space_event_outbox WHERE (tenant_id,space_id)=($1,$2) AND payload #>> '{resource,id}'=$3 AND event_type='space.project_template_published')`,
		owner.TenantID, space.ID, template.ID).Scan(&audit, &outbox))
	if audit != 2 || outbox != 2 {
		t.Fatalf("publication or retry wrote duplicate or missing events: audit=%d outbox=%d", audit, outbox)
	}

	if replay := create(latestRequest); replay != oldProject {
		t.Fatalf("idempotent create switched to the newer template release: %+v / %+v", oldProject, replay)
	}
	explicitConflict := latestRequest
	explicitConflict.TemplateRevision = 1
	_, err = createProjectInOwnSpace(repo, ctx, owner, explicitConflict)
	requireSpaceError(t, err, http.StatusConflict, "idempotency_conflict")
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "找不到历史版本", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: 99})
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	explicit := create(store.CreateProjectInput{Name: "仍可选择首版", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: 1})
	latest := create(store.CreateProjectInput{Name: "最新第二版", SpaceID: space.ID, TemplateID: template.ID})
	projects, err := definitionServiceForTest(repo).Projects(ctx, definitionActorForTest(owner))
	must(t, err)
	for _, clone := range []struct {
		project         store.Project
		version         int64
		fixtureRevision int64
		module          string
		originalView    string
	}{
		{oldProject, 1, v1.Revision, "首版模块", firstView.ID}, {explicit, 1, v1.Revision, "首版模块", firstView.ID},
		{latest, 2, v2.Revision, "第二版模块", secondView.ID},
	} {
		if clone.project.TemplateID != template.ID || clone.project.TemplateRevision != clone.version || !slices.Contains(projects, clone.project) {
			t.Fatalf("project lost template provenance: %+v", clone.project)
		}
		workspace, err := readWorkItemWorkspace(repo, ctx, owner, clone.project.ID)
		must(t, err)
		if workspace.Project.TemplateID != template.ID || workspace.Project.TemplateRevision != clone.version || len(workspace.Modules) != 1 || workspace.Modules[0].Name != clone.module ||
			len(workspace.Records) != 0 || len(workspace.Links) != 0 || len(workspace.Members) != 1 || workspace.Members[0].ID != owner.MemberID {
			t.Fatalf("clone did not use its isolated scope/version: %+v", workspace)
		}
		views, err := newTestViewsReader(t, db, repo).Views(ctx, owner, clone.project.ID)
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
	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceMember.MemberID))
	assertListed(spaceMember, 0, "")
	_, err = definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(spaceMember), template.ID, 1)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	_, err = definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(spaceMember), template.ID)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
}
