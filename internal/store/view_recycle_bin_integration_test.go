package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
)

const unmatchedProjectViewLifecycleRevision store.ProjectViewLifecycleRevision = "9898989898989898989898989898989898989898989898989898989898989898"

func projectViewTombstoneRevisionFixture(t *testing.T, repo *store.Store, actor store.Principal, projectID, viewID string) store.ProjectViewLifecycleRevision {
	t.Helper()
	page, err := viewsServiceForTest(repo).ViewRecycleBin(t.Context(), viewsActorForTest(actor), projectID, store.RecordPageQuery{Limit: 100})
	must(t, err)
	for _, entry := range page.Items {
		if entry.ID == viewID && store.ValidProjectViewLifecycleRevision(entry.Revision) {
			return entry.Revision
		}
	}
	t.Fatalf("deleted view %s did not have a lifecycle proof", viewID)
	return ""
}

func TestViewRecycleBinsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	other := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "视图回收空间")
	must(t, err)
	separate, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "其他视图空间")
	must(t, err)
	for _, member := range []store.Principal{reader, other} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
		must(t, err)
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, nodeFlowConfiguration())
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "视图回收项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{reader, other} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
		must(t, err)
	}
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "固定清单条目"}, "")
	must(t, err)
	assertEntry := func(entry store.ViewRecycleBinEntry, id, name, visibility, by string) {
		t.Helper()
		if entry.ID != id || entry.Name != name || entry.Visibility != visibility || entry.DeletedAt.IsZero() ||
			entry.DeletedByMemberID != by || !store.ValidProjectViewLifecycleRevision(entry.Revision) {
			t.Fatalf("wrong recycle entry: %+v", entry)
		}
	}
	assertEmpty := func(page store.ViewRecycleBinPage) {
		t.Helper()
		if len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("unexpected recycled views: %+v", page)
		}
	}
	shared, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: "共享的固定清单", Mode: "list", TypeID: "delivery",
		Visibility: "shared", Scope: "fixed", RecordIDs: &[]string{record.ID},
		Access: &store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}}},
	})
	must(t, err)
	personal, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(reader), project.ID, store.ViewInput{Name: "个人清单", Mode: "list", TypeID: "delivery", Visibility: "private"})
	must(t, err)
	second, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: "另一个共享清单", Mode: "list", TypeID: "delivery", Visibility: "shared"})
	must(t, err)
	must(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(admin), project.ID, shared.ID, shared.LifecycleRevision))
	must(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(admin), project.ID, second.ID, second.LifecycleRevision))
	must(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(reader), project.ID, personal.ID, personal.LifecycleRevision))
	viewsReader := newTestViewsReader(t, db, repo)
	_, err = viewsReader.View(ctx, reader, project.ID, shared.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = queryRecords(repo, ctx, admin, project.ID, store.RecordQueryInput{ViewID: shared.ID})
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	active, err := viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if len(active) != 0 {
		t.Fatalf("deleted views still appear in active list: %+v", active)
	}
	page, err := viewsServiceForTest(repo).ViewRecycleBin(ctx, viewsActorForTest(admin), project.ID, store.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("project recycle bin did not page: %+v", page)
	}
	assertEntry(page.Items[0], second.ID, second.Name, "shared", admin.MemberID)
	_, err = viewsServiceForTest(repo).ViewRecycleBin(ctx, viewsActorForTest(other), project.ID, store.RecordPageQuery{Cursor: page.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	next, err := viewsServiceForTest(repo).ViewRecycleBin(ctx, viewsActorForTest(admin), project.ID, store.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	must(t, err)
	if len(next.Items) != 1 || next.NextCursor != "" {
		t.Fatalf("unstable recycle pagination: %+v", next)
	}
	assertEntry(next.Items[0], shared.ID, shared.Name, "shared", admin.MemberID)
	mine, err := viewsServiceForTest(repo).ViewRecycleBin(ctx, viewsActorForTest(reader), project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(mine.Items) != 1 {
		t.Fatalf("project recycle bin leaked another owner's entry: %+v", mine)
	}
	assertEntry(mine.Items[0], personal.ID, personal.Name, "private", reader.MemberID)
	_, err = viewsServiceForTest(repo).RestoreViewFromRecycleBin(ctx, viewsActorForTest(reader), project.ID, shared.ID, next.Items[0].Revision)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = viewsServiceForTest(repo).RestoreViewFromRecycleBin(ctx, viewsActorForTest(admin), project.ID, shared.ID, shared.LifecycleRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_view_revision")
	restored, err := viewsServiceForTest(repo).RestoreViewFromRecycleBin(ctx, viewsActorForTest(admin), project.ID, shared.ID, next.Items[0].Revision)
	must(t, err)
	assertEntry(restored, shared.ID, shared.Name, "shared", admin.MemberID)
	restoredView, err := viewsReader.View(ctx, admin, project.ID, shared.ID)
	must(t, err)
	if restored.Revision != restoredView.LifecycleRevision || restored.Revision == shared.LifecycleRevision ||
		restored.Revision == next.Items[0].Revision {
		t.Fatal("restored active token did not match the new lifecycle or fenced stale tokens")
	}
	fixed, err := queryRecords(repo, ctx, reader, project.ID, store.RecordQueryInput{ViewID: shared.ID})
	must(t, err)
	if len(fixed.Items) != 1 || fixed.Items[0].ID != record.ID {
		t.Fatalf("restoring project view lost grants or fixed membership: %+v", fixed)
	}
	_, err = viewsReader.View(ctx, other, project.ID, shared.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = viewsServiceForTest(repo).RestoreViewFromRecycleBin(ctx, viewsActorForTest(reader), project.ID, personal.ID, mine.Items[0].Revision)
	must(t, err)
	mine, err = viewsServiceForTest(repo).ViewRecycleBin(ctx, viewsActorForTest(reader), project.ID, store.RecordPageQuery{})
	must(t, err)
	assertEmpty(mine)
	var audited int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3)
		AND event_type='project.view_restored' AND project_configuration_audit_allows(event_type,resource_type)`, admin.TenantID, project.ID, shared.ID).Scan(&audited))
	if audited != 1 {
		t.Fatalf("project view restoration did not enter configuration audit: %d", audited)
	}

	panorama, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{Name: "空间固定清单", Visibility: "shared", SpaceID: space.ID,
		Scope: "fixed", Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
		Records: &[]store.PanoramaViewRecordRef{{ProjectID: project.ID, RecordID: record.ID}},
	})
	must(t, err)
	panorama, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(admin), panorama.ID)
	must(t, err)
	must(t, viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(admin), panorama.ID, panorama.Revision))
	_, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(reader), panorama.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = queryPanoramaView(repo, ctx, admin, panorama.ID, panoramafixture.ViewQueryInput{})
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	spacePage, err := viewsServiceForTest(repo).PanoramaViewRecycleBin(ctx, viewsActorForTest(admin), space.ID, store.RecordPageQuery{})
	must(t, err)
	if len(spacePage.Items) != 1 {
		t.Fatalf("missing recycled panorama view: %+v", spacePage)
	}
	tombstone := spacePage.Items[0]
	if tombstone.ID != panorama.ID || tombstone.Name != panorama.Name || tombstone.Visibility != "shared" ||
		tombstone.DeletedAt.IsZero() || tombstone.DeletedByMemberID != admin.MemberID ||
		!store.ValidPanoramaRecycleRevision(tombstone.Revision) {
		t.Fatalf("wrong panorama recycle entry: %+v", tombstone)
	}
	spacePage, err = viewsServiceForTest(repo).PanoramaViewRecycleBin(ctx, viewsActorForTest(reader), space.ID, store.RecordPageQuery{})
	must(t, err)
	if len(spacePage.Items) != 0 || spacePage.NextCursor != "" {
		t.Fatalf("shared tombstone appeared for a space member: %+v", spacePage)
	}
	_, err = viewsServiceForTest(repo).RestorePanoramaViewFromRecycleBin(ctx, viewsActorForTest(reader), space.ID, panorama.ID, tombstone.Revision)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = viewsServiceForTest(repo).RestorePanoramaViewFromRecycleBin(ctx, viewsActorForTest(admin), separate.ID, panorama.ID, tombstone.Revision)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = viewsServiceForTest(repo).RestorePanoramaViewFromRecycleBin(ctx, viewsActorForTest(admin), space.ID, panorama.ID, store.PanoramaRecycleRevision(panorama.Revision))
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	back, err := viewsServiceForTest(repo).RestorePanoramaViewFromRecycleBin(ctx, viewsActorForTest(admin), space.ID, panorama.ID, tombstone.Revision)
	must(t, err)
	reloaded, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(admin), panorama.ID)
	must(t, err)
	if back.ID != panorama.ID || back.Name != panorama.Name || back.Visibility != "shared" || back.Scope != "fixed" ||
		!store.ValidPanoramaSettingsRevision(back.Revision) || back.Revision != reloaded.Revision || back.Revision == panorama.Revision {
		t.Fatalf("restore did not return the live view settings: %+v", back)
	}
	staleName := "来自回收前版本的修改"
	_, err = viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(admin), back.ID, store.PanoramaViewEditInput{Revision: panorama.Revision, Name: &staleName})
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	requireDomainError(t, viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(admin), back.ID, panorama.Revision),
		http.StatusConflict, "stale_panorama_view_revision")
	panoramic, err := queryPanoramaView(repo, ctx, reader, panorama.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	if len(panoramic.Items) != 1 || panoramic.Items[0].Record.ID != record.ID {
		t.Fatalf("restoring panorama view lost its fixed membership: %+v", panoramic)
	}
	must(t, viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(admin), back.ID, back.Revision))
	spacePage, err = viewsServiceForTest(repo).PanoramaViewRecycleBin(ctx, viewsActorForTest(admin), space.ID, store.RecordPageQuery{})
	must(t, err)
	if len(spacePage.Items) != 1 || spacePage.Items[0].ID != back.ID || spacePage.Items[0].Revision == tombstone.Revision {
		t.Fatalf("second deletion did not produce a fresh tombstone: %+v", spacePage)
	}
	_, err = viewsServiceForTest(repo).RestorePanoramaViewFromRecycleBin(ctx, viewsActorForTest(admin), space.ID, back.ID, tombstone.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	_, err = viewsServiceForTest(repo).RestorePanoramaViewFromRecycleBin(ctx, viewsActorForTest(admin), space.ID, back.ID, spacePage.Items[0].Revision)
	must(t, err)
}
