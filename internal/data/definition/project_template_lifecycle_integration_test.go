package definition_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseProjectTemplateLifecycle(t *testing.T, db *sql.DB, repo *projectfixture.World, owner, spaceMember, spaceAdminOnly, projectOnly, foreign testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "模板生命周期")
	must(t, err)
	configuration := projectfixture.SampleDefinition()
	configuration.Revision = 1
	configuration.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	configuration.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"内部验证默认内容"`)
	v1 := publishDefinitionTemplate(t, repo, owner, space.ID, configuration)
	newSource := func(name string, release configmodel.ProjectTemplateRelease, moduleName string) (definitionmodel.Project, configmodel.ProjectConfig, viewsmodel.SavedView) {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, spaceMember.MemberID, "admin")
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, projectOnly.MemberID, "admin")
		must(t, err)
		view, err := repo.Views.CreateView(ctx, viewActor(owner), project.ID, configmodel.ViewInput{Name: moduleName, TypeID: "bug", Mode: "list", Visibility: "shared"})
		must(t, err)
		_, err = repo.Views.CreateView(ctx, viewActor(owner), project.ID, configmodel.ViewInput{Name: "个人视图", TypeID: "bug", Mode: "list", Visibility: "private"})
		must(t, err)
		config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		config.Modules = []configmodel.Module{{ID: "bugs", TypeID: "bug", Name: moduleName, DefaultViewID: view.ID}}
		config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(config))
		must(t, err)
		_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "不应复制的实例",
			AssigneeIDs: []string{spaceMember.MemberID}, RoleAssignments: map[string][]string{"qa": {spaceMember.MemberID}}}, "")
		must(t, err)
		return project, config, view
	}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceMember.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceAdminOnly.MemberID, "admin")
	must(t, err)
	firstSource, sourceConfig, firstView := newSource("首版来源", v1, "首版模块")
	firstPreview, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(owner), firstSource.ID)
	must(t, err)
	input := configmodel.CreateTemplateInput{ProjectID: firstSource.ID, CapturePreviewHash: firstPreview.PreviewHash, Name: "未发布模板", Description: "第一版草稿", DraftOnly: true}
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(spaceMember), input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(projectOnly), input)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), input)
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
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), template.ID)
	must(t, err)
	if draft.DraftRevision != 1 || draft.ProjectID != firstSource.ID || len(draft.Configuration.Modules) != 1 || draft.Configuration.Modules[0].Name != "首版模块" {
		t.Fatalf("initial draft does not match the source capture: %+v", draft)
	}
	_, err = repo.Definition.TemplateDraft(ctx, definitionActorForTest(spaceMember), template.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	for _, actor := range []testworld.Actor{owner, spaceAdminOnly, spaceMember, foreign} {
		drafts, err := repo.Definition.TemplateDrafts(ctx, definitionActorForTest(actor))
		must(t, err)
		index := slices.IndexFunc(drafts, func(item configmodel.ProjectTemplateDraftSummary) bool {
			return item.ID == template.ID && item.DraftRevision == 1
		})
		// Space administrators manage the draft; only source project administrators see its provenance.
		if (index >= 0) != (actor == owner || actor == spaceAdminOnly) ||
			(index >= 0 && (drafts[index].ProjectID == firstSource.ID) != (actor == owner)) {
			t.Fatalf("incorrect draft catalog scope for %+v: %+v", actor, drafts)
		}
	}
	assertListed := func(actor testworld.Actor, revision int64, name string) {
		t.Helper()
		catalog, err := repo.Definition.Templates(ctx, definitionActorForTest(actor))
		must(t, err)
		index := slices.IndexFunc(catalog, func(item configmodel.Template) bool { return item.ID == template.ID })
		if revision == 0 && index == -1 {
			return
		}
		if revision == 0 || index == -1 || catalog[index].Revision != revision || catalog[index].Name != name {
			t.Fatalf("catalog does not expose expected published version %d for %s: %+v", revision, actor.MemberID, catalog)
		}
	}
	assertListed(owner, 0, "")
	assertListed(spaceMember, 0, "")
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), template.ID, 1)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "未发布不能建项", SpaceID: space.ID, TemplateID: template.ID})
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	sourceConfig.Modules[0].Name = "来源草稿之后变动"
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), firstSource.ID, projectContent(sourceConfig))
	must(t, err)
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: "模板第一版", Description: "固定首版来源",
	})
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision - 1})
	requireDomainError(t, err, http.StatusConflict, "stale_template_draft")
	first, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	if first.ID != template.ID || first.Revision != 1 || first.PublishedAt.IsZero() ||
		len(first.Configuration.Modules) != 1 || first.Configuration.Modules[0].Name != "首版模块" || len(first.SharedViews) != 1 || first.SharedViews[0].Name != firstView.Name {
		t.Fatalf("publish re-read the source or lost the captured config: %+v", first)
	}
	assertListed(spaceMember, 1, first.Name)
	viewerPreview, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(spaceMember), template.ID, first.Revision)
	must(t, err)
	if viewerPreview.Definition == nil || viewerPreview.Definition.Types[0].FieldBindings[1].DefaultValue != nil ||
		first.Definition == nil || first.Definition.Types[0].FieldBindings[1].DefaultValue == nil {
		t.Fatal("managed preview did not apply restricted default visibility")
	}
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(projectOnly), template.ID, first.Revision)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(foreign), template.ID, first.Revision)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(spaceMember), configmodel.CreateProjectInput{Name: "空间成员建项", SpaceID: space.ID, TemplateID: template.ID})
	requireDomainError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")

	latestRequest := configmodel.CreateProjectInput{Name: "发布当时采用首版", SpaceID: space.ID, TemplateID: template.ID, IdempotencyKey: "template-lifecycle-v1"}
	create := func(input configmodel.CreateProjectInput) definitionmodel.Project {
		t.Helper()
		project, err := createDefinitionProject(ctx, repo, owner, input)
		must(t, err)
		return project
	}
	oldProject := create(latestRequest)
	fresh, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), v1.ID, v1.Revision)
	must(t, err)
	configuration = *fresh.Definition
	configuration.Types[0].Name = "第二版缺陷"
	changed, err := saveTemplateFixture(ctx, repo, definitionActorForTest(owner), v1.ID, configuration)
	must(t, err)
	v2, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), v1.ID, configmodel.PublishProjectTemplateDraftInput{
		DraftRevision: changed.DraftRevision,
	})
	must(t, err)
	secondSource, _, secondView := newSource("其次来源", v2, "第二版模块")
	wrongSpaceProject := create(configmodel.CreateProjectInput{Name: "不同项目空间"})
	wrongSpacePreview, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(owner), wrongSpaceProject.ID)
	must(t, err)
	secondDraftInput := configmodel.SaveProjectTemplateDraftInput{CapturePreviewHash: wrongSpacePreview.PreviewHash, DraftRevision: draft.DraftRevision, Name: "模板第二版", Description: "同空间重新捕获", ProjectID: wrongSpaceProject.ID}
	_, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, secondDraftInput)
	requireDomainError(t, err, http.StatusBadRequest, "template_source_scope_mismatch")
	secondPreview, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(owner), secondSource.ID)
	must(t, err)
	secondDraftInput.ProjectID, secondDraftInput.CapturePreviewHash = secondSource.ID, secondPreview.PreviewHash
	nextDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, secondDraftInput)
	must(t, err)
	if nextDraft.DraftRevision != draft.DraftRevision+1 || nextDraft.ProjectID != secondSource.ID || nextDraft.Revision != 1 ||
		len(nextDraft.Configuration.Modules) != 1 || nextDraft.Configuration.Modules[0].Name != "第二版模块" {
		t.Fatalf("recapture did not preserve the stable identity and updated draft: %+v", nextDraft)
	}
	assertListed(owner, 1, first.Name)
	_, err = repo.Definition.DeleteProject(ctx, definitionActorForTest(owner), secondSource.ID, secondSource.LifecycleRevision)
	must(t, err)
	ready, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(spaceAdminOnly), template.ID, nextDraft.DraftRevision)
	must(t, err)
	if !ready.CanPublish {
		t.Fatalf("source lifecycle affected publication readiness: %+v", ready)
	}

	type publication struct {
		release configmodel.ProjectTemplateRelease
		err     error
	}
	start := make(chan struct{})
	publications := make(chan publication, 2)
	for range 2 {
		go func() {
			<-start
			release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(spaceAdminOnly), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: nextDraft.DraftRevision})
			publications <- publication{release, err}
		}()
	}
	staleSave := make(chan error, 1)
	go func() {
		<-start
		_, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, secondDraftInput)
		staleSave <- err
	}()
	close(start)
	firstCall, secondCall, staleErr := <-publications, <-publications, <-staleSave
	must(t, firstCall.err)
	must(t, secondCall.err)
	requireDomainError(t, staleErr, http.StatusConflict, "stale_template_draft")
	second := firstCall.release
	if !reflect.DeepEqual(second, secondCall.release) || second.ID != template.ID || second.Revision != 2 ||
		len(second.SharedViews) != 1 || second.SharedViews[0].Name != secondView.Name || second.SourceProjectID != "" {
		t.Fatalf("concurrent publication changed immutable results: %+v / %+v", firstCall, secondCall)
	}
	replayFirst, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	if !reflect.DeepEqual(first, replayFirst) {
		t.Fatalf("old publication replay changed after newer drafts: %+v / %+v", first, replayFirst)
	}
	assertListed(owner, 2, second.Name)
	versions, err := repo.Definition.TemplateReleases(ctx, definitionActorForTest(spaceMember), template.ID)
	must(t, err)
	if len(versions) != 2 || versions[0].Revision != 2 || versions[1].Revision != 1 {
		t.Fatalf("template versions are not stable/latest first: %+v", versions)
	}
	firstAgain, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), template.ID, 1)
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
	_, err = createDefinitionProject(ctx, repo, owner, explicitConflict)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "找不到历史版本", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: 99})
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	explicit := create(configmodel.CreateProjectInput{Name: "仍可选择首版", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: 1})
	latest := create(configmodel.CreateProjectInput{Name: "最新第二版", SpaceID: space.ID, TemplateID: template.ID})
	projects, err := repo.Definition.Projects(ctx, definitionActorForTest(owner))
	must(t, err)
	for _, clone := range []struct {
		project         definitionmodel.Project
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
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(owner), clone.project.ID)
		must(t, err)
		projectRecords, err := repo.ProjectRecords(ctx, workItemActor(owner), clone.project.ID)
		must(t, err)
		projectMembers, err := repo.Definition.ProjectMembers(ctx, definitionActorForTest(owner), clone.project.ID)
		must(t, err)
		if workspace.Project.TemplateID != template.ID || workspace.Project.TemplateRevision != clone.version || len(workspace.Modules) != 1 || workspace.Modules[0].Name != clone.module ||
			len(projectRecords) != 0 || len(projectMembers) != 1 || projectMembers[0].ID != owner.MemberID {
			t.Fatalf("clone did not use its isolated scope/version: %+v", workspace)
		}
		views, err := readTemplateViews(ctx, repo, testSubject(owner), clone.project.ID)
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
	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceMember.MemberID))
	assertListed(spaceMember, 0, "")
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(spaceMember), template.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.Definition.TemplateDraft(ctx, definitionActorForTest(spaceMember), template.ID)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
}
