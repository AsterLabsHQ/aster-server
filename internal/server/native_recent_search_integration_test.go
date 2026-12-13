package server_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
)

func assertRecentSearchIDs(t *testing.T, items []searchfixture.RecentSearchItem, want ...string) {
	t.Helper()
	ids := make([]string, 0, len(items))
	for index, item := range items {
		ids = append(ids, item.ID)
		if item.AccessedAt.IsZero() || item.Title == "" || item.SpaceID == "" || item.APIPath == "" {
			t.Fatalf("incomplete recent item %+v", item)
		}
		if index > 0 && items[index-1].AccessedAt.Before(item.AccessedAt) {
			t.Fatalf("recent items are out of order: %+v then %+v", items[index-1], item)
		}
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("recent IDs = %v, want %v", ids, want)
	}
}

func TestRecentSearchItemsExplicitMarksAndCurrentPermissionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	project := newSearchAcceptanceProject(t, repo, admin, "最近访问权限项目", projectfixture.SampleDefinition())
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), project.SpaceID, member.MemberID, "member")
	must(t, err)
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "最近访问视图组", MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	record := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "最近访问工作项"})
	private, err := repo.Views.CreateView(ctx, viewFixtureActor(t, member), project.ID, viewsmodel.ViewInput{
		Name: "最近访问私人视图", TypeID: "bug", Visibility: "private", Mode: "list",
	})
	must(t, err)
	restricted, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "最近访问受限视图", TypeID: "bug", Visibility: "shared", Mode: "list",
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: group.ID, Role: "viewer"}}},
	})
	must(t, err)
	panorama, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "最近访问空间全景", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
	})
	must(t, err)
	board, err := repo.Views.CreateMetricBoard(ctx, viewFixtureActor(t, admin), viewsmodel.MetricBoardScope{ProjectID: project.ID}, viewsmodel.MetricBoardInput{Name: "最近访问看板"})
	must(t, err)

	recent := func(actor testworld.Actor) []searchfixture.RecentSearchItem {
		t.Helper()
		items, err := recentSearchItemsNative(t, repo, ctx, actor)
		must(t, err)
		return items
	}
	mark := func(ref searchfixture.RecentSearchItemRef) {
		t.Helper()
		must(t, recordRecentSearchItemNative(repo, ctx, member, ref))
	}
	recordRef := searchfixture.RecentSearchItemRef{Kind: "work_item", ProjectID: project.ID, ID: record.ID}
	privateRef := searchfixture.RecentSearchItemRef{Kind: "view", ProjectID: project.ID, ID: private.ID}
	restrictedRef := searchfixture.RecentSearchItemRef{Kind: "view", ProjectID: project.ID, ID: restricted.ID}
	panoramaRef := searchfixture.RecentSearchItemRef{Kind: "view", ID: panorama.ID}
	boardRef := searchfixture.RecentSearchItemRef{Kind: "dashboard", ProjectID: project.ID, ID: board.ID}

	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, member), project.ID, record.ID)
	must(t, err)
	_, err = newTestViewsReader(t, db, repo).View(ctx, member, project.ID, private.ID)
	must(t, err)
	assertRecentSearchIDs(t, recent(member))
	var persisted int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM search_recent_items WHERE (tenant_id,member_id)=($1,$2)`,
		member.TenantID, member.MemberID).Scan(&persisted))
	if persisted != 0 {
		t.Fatalf("detail reads wrote %d recent items", persisted)
	}

	requireViewStatus(t, recordRecentSearchItemNative(repo, ctx, admin, privateRef), http.StatusNotFound)
	for _, ref := range []searchfixture.RecentSearchItemRef{
		{Kind: "chart", ID: board.ID}, {Kind: "work_item", ID: record.ID},
		{Kind: "view", ProjectID: project.ID, ID: " "},
	} {
		requireViewStatus(t, recordRecentSearchItemNative(repo, ctx, member, ref), http.StatusBadRequest)
	}
	requireViewStatus(t, recordRecentSearchItemNative(repo, ctx, member, searchfixture.RecentSearchItemRef{
		Kind: "work_item", ProjectID: project.ID, ID: "019b76da-a800-7000-8001-000000089999",
	}), http.StatusNotFound)

	mark(recordRef)
	first := recent(member)
	assertRecentSearchIDs(t, first, record.ID)
	for _, ref := range []searchfixture.RecentSearchItemRef{privateRef, restrictedRef, panoramaRef, boardRef} {
		mark(ref)
	}
	assertRecentSearchIDs(t, recent(member), board.ID, panorama.ID, restricted.ID, private.ID, record.ID)
	mark(panoramaRef)
	assertRecentSearchIDs(t, recent(member), panorama.ID, board.ID, restricted.ID, private.ID, record.ID)
	mark(searchfixture.RecentSearchItemRef{Kind: "dashboard", ID: board.ID})
	assertRecentSearchIDs(t, recent(member), board.ID, panorama.ID, restricted.ID, private.ID, record.ID)
	mark(recordRef)
	items := recent(member)
	assertRecentSearchIDs(t, items, record.ID, board.ID, panorama.ID, restricted.ID, private.ID)
	if !items[0].AccessedAt.After(first[0].AccessedAt) || items[0].Kind != "work_item" ||
		items[0].ProjectID != project.ID || items[0].APIPath != "/open/v1/projects/"+project.ID+"/records/"+record.ID ||
		items[1].OwnerKind != "project" || items[1].OwnerID != project.ID ||
		items[2].ProjectID != "" || items[2].OwnerKind != "space" || items[2].OwnerID != project.SpaceID {
		t.Fatalf("repeat mark failed to refresh access time or returned wrong metadata: %+v", items)
	}
	assertRecentSearchIDs(t, recent(admin))

	suggest, err := suggestSearchNative(t, repo, ctx, member, " 　\t ")
	must(t, err)
	if len(suggest.Groups) != 0 || suggest.RecentItems == nil || !reflect.DeepEqual(*suggest.RecentItems, items) {
		t.Fatalf("blank suggestion did not return the same recent items: %+v", suggest)
	}
	suggest, err = suggestSearchNative(t, repo, ctx, member, record.Title)
	must(t, err)
	if suggest.RecentItems != nil || len(searchWorkItemGroup(t, suggest).Items) != 1 {
		t.Fatalf("nonblank suggestion returned history instead of title candidates: %+v", suggest)
	}

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, repo, admin, project, "最近访问应用", "viewer", scopes)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	mixed := app
	mixed.MemberID = member.MemberID
	for _, actor := range []testworld.Actor{app, mixed} {
		requireDomainError(t, recordRecentSearchItemNative(repo, ctx, actor, recordRef), http.StatusForbidden, "application_operation_forbidden")
		_, err = recentSearchItemsNative(t, repo, ctx, actor)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	missingMember := testworld.Actor{TenantID: member.TenantID}
	requireDomainError(t, recordRecentSearchItemNative(repo, ctx, missingMember, recordRef), http.StatusForbidden, "tenant_membership_required")
	_, err = recentSearchItemsNative(t, repo, ctx, missingMember)
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	suggest, err = suggestSearchNative(t, repo, ctx, app, "")
	must(t, err)
	if len(suggest.Groups) != 0 || suggest.RecentItems != nil {
		t.Fatalf("application received member history: %+v", suggest)
	}

	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForAPITest(t, admin), project.SpaceID, member.MemberID))
	assertRecentSearchIDs(t, recent(member), record.ID, board.ID, restricted.ID, private.ID)
	requireViewStatus(t, recordRecentSearchItemNative(repo, ctx, member, panoramaRef), http.StatusNotFound)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	assertRecentSearchIDs(t, recent(member), record.ID, board.ID, private.ID)
	requireViewStatus(t, recordRecentSearchItemNative(repo, ctx, member, restrictedRef), http.StatusNotFound)

	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, record.ID)))
	assertRecentSearchIDs(t, recent(member), board.ID, private.ID)
	requireViewStatus(t, recordRecentSearchItemNative(repo, ctx, member, recordRef), http.StatusNotFound)
	_, err = repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, recycleFixtureRevision(t, repo, admin, project.ID, record.ID))
	must(t, err)
	mark(recordRef)
	assertRecentSearchIDs(t, recent(member), record.ID, board.ID, private.ID)
	must(t, repo.Views.DeleteMetricBoard(ctx, viewFixtureActor(t, admin), board.ID, board.Revision))
	assertRecentSearchIDs(t, recent(member), record.ID, private.ID)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID))
	assertRecentSearchIDs(t, recent(member))
	suggest, err = suggestSearchNative(t, repo, ctx, member, "")
	must(t, err)
	if len(suggest.Groups) != 0 || suggest.RecentItems == nil || len(*suggest.RecentItems) != 0 {
		t.Fatalf("empty history after revocation revealed hidden slots: %+v", suggest)
	}
}

func TestRecentSearchItemsConcurrencyKeepsTheLatestHundredOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	db.SetMaxOpenConns(6)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	project := newSearchAcceptanceProject(t, repo, admin, "最近访问容量项目", projectfixture.SampleDefinition())
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
	must(t, err)
	const started = 96
	const concurrent = 12
	refs := make([]searchfixture.RecentSearchItemRef, started+concurrent)
	for index := range refs {
		record := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "bug", Title: fmt.Sprintf("最近访问容量项目 %03d", index),
		})
		refs[index] = searchfixture.RecentSearchItemRef{Kind: "work_item", ProjectID: project.ID, ID: record.ID}
		if index < started {
			must(t, recordRecentSearchItemNative(repo, ctx, member, refs[index]))
		}
	}
	must(t, recordRecentSearchItemNative(repo, ctx, admin, refs[0]))

	begin := make(chan struct{})
	errs := make(chan error, concurrent)
	var workers sync.WaitGroup
	for _, ref := range refs[started:] {
		workers.Go(func() {
			<-begin
			errs <- recordRecentSearchItemNative(repo, ctx, member, ref)
		})
	}
	close(begin)
	workers.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}

	items, err := recentSearchItemsNative(t, repo, ctx, member)
	must(t, err)
	var persistedCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM search_recent_items WHERE (tenant_id,member_id)=($1,$2)`,
		member.TenantID, member.MemberID).Scan(&persistedCount))
	if len(items) != 100 || persistedCount != 100 {
		t.Fatalf("concurrent marks left %d stored and %d visible entries, want 100", persistedCount, len(items))
	}
	seen := make(map[string]bool, len(items))
	for index, item := range items {
		if seen[item.ID] || (index > 0 && items[index-1].AccessedAt.Before(item.AccessedAt)) {
			t.Fatalf("duplicate or out-of-order item at %d: %+v", index, item)
		}
		seen[item.ID] = true
	}
	evicted := len(refs) - 100
	for index, ref := range refs {
		if seen[ref.ID] != (index >= evicted) {
			t.Fatalf("wrong access retention for fixture %d: retained=%t", index, seen[ref.ID])
		}
	}
	items, err = recentSearchItemsNative(t, repo, ctx, admin)
	must(t, err)
	assertRecentSearchIDs(t, items, refs[0].ID)
}
