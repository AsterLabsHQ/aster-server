package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

const unmatchedProjectViewLifecycleRevision viewsmodel.ProjectViewLifecycleRevision = "9898989898989898989898989898989898989898989898989898989898989898"

func projectViewTombstoneRevisionFixture(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID, viewID string) viewsmodel.ProjectViewLifecycleRevision {
	t.Helper()
	page, err := repo.Views.ViewRecycleBin(t.Context(), viewFixtureActor(t, actor), projectID, viewsmodel.RecordPageQuery{Limit: 100})
	must(t, err)
	for _, entry := range page.Items {
		if entry.ID == viewID && viewsmodel.ValidProjectViewLifecycleRevision(entry.Revision) {
			return entry.Revision
		}
	}
	t.Fatalf("deleted view %s did not have a lifecycle proof", viewID)
	return ""
}

func TestViewRecycleBinsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	other := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "视图回收空间")
	must(t, err)
	separate, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "其他视图空间")
	must(t, err)
	for _, member := range []testworld.Actor{reader, other} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, member.MemberID, "member")
		must(t, err)
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, projectfixture.NodeFlowDefinition())
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "视图回收项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []testworld.Actor{reader, other} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
	}
	record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "固定清单条目"}, "")
	must(t, err)
	assertEntry := func(entry viewsmodel.ViewRecycleBinEntry, id, name, visibility, by string) {
		t.Helper()
		if entry.ID != id || entry.Name != name || entry.Visibility != visibility || entry.DeletedAt.IsZero() ||
			entry.DeletedByMemberID != by || !viewsmodel.ValidProjectViewLifecycleRevision(entry.Revision) {
			t.Fatalf("wrong recycle entry: %+v", entry)
		}
	}
	assertEmpty := func(page viewsmodel.ViewRecycleBinPage) {
		t.Helper()
		if len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("unexpected recycled views: %+v", page)
		}
	}
	shared, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{Name: "共享的固定清单", Mode: "list", TypeID: "delivery",
		Visibility: "shared", Scope: "fixed", RecordIDs: &[]string{record.ID},
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}}},
	})
	must(t, err)
	personal, err := repo.Views.CreateView(ctx, viewFixtureActor(t, reader), project.ID, viewsmodel.ViewInput{Name: "个人清单", Mode: "list", TypeID: "delivery", Visibility: "private"})
	must(t, err)
	second, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{Name: "另一个共享清单", Mode: "list", TypeID: "delivery", Visibility: "shared"})
	must(t, err)
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, shared.LifecycleRevision))
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, second.ID, second.LifecycleRevision))
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, reader), project.ID, personal.ID, personal.LifecycleRevision))
	viewsReader := newTestViewsReader(t, db, repo)
	_, err = viewsReader.View(ctx, reader, project.ID, shared.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, workitemquery.RecordQueryInput{ViewID: shared.ID})
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	active, err := viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if len(active) != 0 {
		t.Fatalf("deleted views still appear in active list: %+v", active)
	}
	page, err := repo.Views.ViewRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("project recycle bin did not page: %+v", page)
	}
	assertEntry(page.Items[0], second.ID, second.Name, "shared", admin.MemberID)
	_, err = repo.Views.ViewRecycleBin(ctx, viewFixtureActor(t, other), project.ID, viewsmodel.RecordPageQuery{Cursor: page.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	next, err := repo.Views.ViewRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	must(t, err)
	if len(next.Items) != 1 || next.NextCursor != "" {
		t.Fatalf("unstable recycle pagination: %+v", next)
	}
	assertEntry(next.Items[0], shared.ID, shared.Name, "shared", admin.MemberID)
	mine, err := repo.Views.ViewRecycleBin(ctx, viewFixtureActor(t, reader), project.ID, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(mine.Items) != 1 {
		t.Fatalf("project recycle bin leaked another owner's entry: %+v", mine)
	}
	assertEntry(mine.Items[0], personal.ID, personal.Name, "private", reader.MemberID)
	_, err = repo.Views.RestoreViewFromRecycleBin(ctx, viewFixtureActor(t, reader), project.ID, shared.ID, next.Items[0].Revision)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.Views.RestoreViewFromRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, shared.LifecycleRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_view_revision")
	restored, err := repo.Views.RestoreViewFromRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, next.Items[0].Revision)
	must(t, err)
	assertEntry(restored, shared.ID, shared.Name, "shared", admin.MemberID)
	restoredView, err := viewsReader.View(ctx, admin, project.ID, shared.ID)
	must(t, err)
	if restored.Revision != restoredView.LifecycleRevision || restored.Revision == shared.LifecycleRevision ||
		restored.Revision == next.Items[0].Revision {
		t.Fatal("restored active token did not match the new lifecycle or fenced stale tokens")
	}
	fixed, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, workitemquery.RecordQueryInput{ViewID: shared.ID})
	must(t, err)
	if len(fixed.Items) != 1 || fixed.Items[0].ID != record.ID {
		t.Fatalf("restoring project view lost grants or fixed membership: %+v", fixed)
	}
	_, err = viewsReader.View(ctx, other, project.ID, shared.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.Views.RestoreViewFromRecycleBin(ctx, viewFixtureActor(t, reader), project.ID, personal.ID, mine.Items[0].Revision)
	must(t, err)
	mine, err = repo.Views.ViewRecycleBin(ctx, viewFixtureActor(t, reader), project.ID, viewsmodel.RecordPageQuery{})
	must(t, err)
	assertEmpty(mine)
	var audited int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3)
		AND event_type='project.view_restored' AND project_configuration_audit_allows(event_type,resource_type)`, admin.TenantID, project.ID, shared.ID).Scan(&audited))
	if audited != 1 {
		t.Fatalf("project view restoration did not enter configuration audit: %d", audited)
	}

	panorama, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{Name: "空间固定清单", Visibility: "shared", SpaceID: space.ID,
		Scope: "fixed", Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
		Records: &[]viewsmodel.PanoramaViewRecordRef{{ProjectID: project.ID, RecordID: record.ID}},
	})
	must(t, err)
	panorama, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), panorama.ID)
	must(t, err)
	must(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, admin), panorama.ID, panorama.Revision))
	_, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, reader), panorama.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, admin), panorama.ID, panoramafixture.ViewQueryInput{})
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	spacePage, err := repo.Views.PanoramaViewRecycleBin(ctx, viewFixtureActor(t, admin), space.ID, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(spacePage.Items) != 1 {
		t.Fatalf("missing recycled panorama view: %+v", spacePage)
	}
	tombstone := spacePage.Items[0]
	if tombstone.ID != panorama.ID || tombstone.Name != panorama.Name || tombstone.Visibility != "shared" ||
		tombstone.DeletedAt.IsZero() || tombstone.DeletedByMemberID != admin.MemberID ||
		!viewsmodel.ValidPanoramaRecycleRevision(tombstone.Revision) {
		t.Fatalf("wrong panorama recycle entry: %+v", tombstone)
	}
	spacePage, err = repo.Views.PanoramaViewRecycleBin(ctx, viewFixtureActor(t, reader), space.ID, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(spacePage.Items) != 0 || spacePage.NextCursor != "" {
		t.Fatalf("shared tombstone appeared for a space member: %+v", spacePage)
	}
	_, err = repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewFixtureActor(t, reader), space.ID, panorama.ID, tombstone.Revision)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewFixtureActor(t, admin), separate.ID, panorama.ID, tombstone.Revision)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewFixtureActor(t, admin), space.ID, panorama.ID, viewsmodel.PanoramaRecycleRevision(panorama.Revision))
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	back, err := repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewFixtureActor(t, admin), space.ID, panorama.ID, tombstone.Revision)
	must(t, err)
	reloaded, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), panorama.ID)
	must(t, err)
	if back.ID != panorama.ID || back.Name != panorama.Name || back.Visibility != "shared" || back.Scope != "fixed" ||
		!viewsmodel.ValidPanoramaSettingsRevision(back.Revision) || back.Revision != reloaded.Revision || back.Revision == panorama.Revision {
		t.Fatalf("restore did not return the live view settings: %+v", back)
	}
	staleName := "来自回收前版本的修改"
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), back.ID, viewsmodel.PanoramaViewEditInput{Revision: panorama.Revision, Name: &staleName})
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	requireDomainError(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, admin), back.ID, panorama.Revision),
		http.StatusConflict, "stale_panorama_view_revision")
	panoramic, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), panorama.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	if len(panoramic.Items) != 1 || panoramic.Items[0].Record.ID != record.ID {
		t.Fatalf("restoring panorama view lost its fixed membership: %+v", panoramic)
	}
	must(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, admin), back.ID, back.Revision))
	spacePage, err = repo.Views.PanoramaViewRecycleBin(ctx, viewFixtureActor(t, admin), space.ID, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(spacePage.Items) != 1 || spacePage.Items[0].ID != back.ID || spacePage.Items[0].Revision == tombstone.Revision {
		t.Fatalf("second deletion did not produce a fresh tombstone: %+v", spacePage)
	}
	_, err = repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewFixtureActor(t, admin), space.ID, back.ID, tombstone.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	_, err = repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewFixtureActor(t, admin), space.ID, back.ID, spacePage.Items[0].Revision)
	must(t, err)
}
