package store_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/searchfixture"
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
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	project := newSearchAcceptanceProject(t, repo, admin, "最近访问权限项目", sampleProjectDefinition())
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, member.MemberID, "member")
	must(t, err)
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "最近访问视图组", MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	record := searchFixtureRecord(t, repo, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "最近访问工作项"})
	private, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(member), project.ID, store.ViewInput{
		Name: "最近访问私人视图", TypeID: "bug", Visibility: "private", Mode: "list",
	})
	must(t, err)
	restricted, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "最近访问受限视图", TypeID: "bug", Visibility: "shared", Mode: "list",
		Access: &store.ViewAccessSettings{Mode: "restricted", GroupGrants: []store.ViewAccessGroupGrant{{GroupID: group.ID, Role: "viewer"}}},
	})
	must(t, err)
	panorama, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "最近访问空间全景", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
	})
	must(t, err)
	board, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{ProjectID: project.ID}, store.MetricBoardInput{Name: "最近访问看板"})
	must(t, err)

	recent := func(actor store.Principal) []searchfixture.RecentSearchItem {
		t.Helper()
		items, err := recentSearchItems(repo, ctx, actor)
		must(t, err)
		return items
	}
	mark := func(ref searchfixture.RecentSearchItemRef) {
		t.Helper()
		must(t, recordRecentSearchItem(repo, ctx, member, ref))
	}
	recordRef := searchfixture.RecentSearchItemRef{Kind: "work_item", ProjectID: project.ID, ID: record.ID}
	privateRef := searchfixture.RecentSearchItemRef{Kind: "view", ProjectID: project.ID, ID: private.ID}
	restrictedRef := searchfixture.RecentSearchItemRef{Kind: "view", ProjectID: project.ID, ID: restricted.ID}
	panoramaRef := searchfixture.RecentSearchItemRef{Kind: "view", ID: panorama.ID}
	boardRef := searchfixture.RecentSearchItemRef{Kind: "dashboard", ProjectID: project.ID, ID: board.ID}

	_, err = readWorkItemRecord(repo, ctx, member, project.ID, record.ID)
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

	requireStatus(t, recordRecentSearchItem(repo, ctx, admin, privateRef), http.StatusNotFound)
	for _, ref := range []searchfixture.RecentSearchItemRef{
		{Kind: "chart", ID: board.ID}, {Kind: "work_item", ID: record.ID},
		{Kind: "view", ProjectID: project.ID, ID: " "},
	} {
		requireStatus(t, recordRecentSearchItem(repo, ctx, member, ref), http.StatusBadRequest)
	}
	requireStatus(t, recordRecentSearchItem(repo, ctx, member, searchfixture.RecentSearchItemRef{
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

	suggest, err := suggestSearch(repo, ctx, member, " 　\t ")
	must(t, err)
	if len(suggest.Groups) != 0 || suggest.RecentItems == nil || !reflect.DeepEqual(*suggest.RecentItems, items) {
		t.Fatalf("blank suggestion did not return the same recent items: %+v", suggest)
	}
	suggest, err = suggestSearch(repo, ctx, member, record.Title)
	must(t, err)
	if suggest.RecentItems != nil || len(searchWorkItemGroup(t, suggest).Items) != 1 {
		t.Fatalf("nonblank suggestion returned history instead of title candidates: %+v", suggest)
	}

	scopes := []string{store.ApplicationScopeWorkItemsRead}
	credential := installLinkTestApplication(t, repo, admin, project, "最近访问应用", "viewer", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	mixed := app
	mixed.MemberID = member.MemberID
	for _, actor := range []store.Principal{app, mixed} {
		requireDomainError(t, recordRecentSearchItem(repo, ctx, actor, recordRef), http.StatusForbidden, "application_operation_forbidden")
		_, err = recentSearchItems(repo, ctx, actor)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	missingMember := store.Principal{TenantID: member.TenantID}
	requireDomainError(t, recordRecentSearchItem(repo, ctx, missingMember, recordRef), http.StatusForbidden, "tenant_membership_required")
	_, err = recentSearchItems(repo, ctx, missingMember)
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	suggest, err = suggestSearch(repo, ctx, app, "")
	must(t, err)
	if len(suggest.Groups) != 0 || suggest.RecentItems != nil {
		t.Fatalf("application received member history: %+v", suggest)
	}

	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, member.MemberID))
	assertRecentSearchIDs(t, recent(member), record.ID, board.ID, restricted.ID, private.ID)
	requireStatus(t, recordRecentSearchItem(repo, ctx, member, panoramaRef), http.StatusNotFound)
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	assertRecentSearchIDs(t, recent(member), record.ID, board.ID, private.ID)
	requireStatus(t, recordRecentSearchItem(repo, ctx, member, restrictedRef), http.StatusNotFound)

	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, record.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, record.ID)))
	assertRecentSearchIDs(t, recent(member), board.ID, private.ID)
	requireStatus(t, recordRecentSearchItem(repo, ctx, member, recordRef), http.StatusNotFound)
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, admin, project.ID, record.ID, recycleFixtureRevision(t, repo, admin, project.ID, record.ID))
	must(t, err)
	mark(recordRef)
	assertRecentSearchIDs(t, recent(member), record.ID, board.ID, private.ID)
	must(t, viewsServiceForTest(repo).DeleteMetricBoard(ctx, viewsActorForTest(admin), board.ID, board.Revision))
	assertRecentSearchIDs(t, recent(member), record.ID, private.ID)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID))
	assertRecentSearchIDs(t, recent(member))
	suggest, err = suggestSearch(repo, ctx, member, "")
	must(t, err)
	if len(suggest.Groups) != 0 || suggest.RecentItems == nil || len(*suggest.RecentItems) != 0 {
		t.Fatalf("empty history after revocation revealed hidden slots: %+v", suggest)
	}
}

func TestRecentSearchItemsConcurrencyKeepsTheLatestHundredOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	db.SetMaxOpenConns(6)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	project := newSearchAcceptanceProject(t, repo, admin, "最近访问容量项目", sampleProjectDefinition())
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
	must(t, err)
	const started = 96
	const concurrent = 12
	refs := make([]searchfixture.RecentSearchItemRef, started+concurrent)
	for index := range refs {
		record := searchFixtureRecord(t, repo, admin, project.ID, store.CreateRecordInput{
			TypeID: "bug", Title: fmt.Sprintf("最近访问容量项目 %03d", index),
		})
		refs[index] = searchfixture.RecentSearchItemRef{Kind: "work_item", ProjectID: project.ID, ID: record.ID}
		if index < started {
			must(t, recordRecentSearchItem(repo, ctx, member, refs[index]))
		}
	}
	must(t, recordRecentSearchItem(repo, ctx, admin, refs[0]))

	begin := make(chan struct{})
	errs := make(chan error, concurrent)
	var workers sync.WaitGroup
	for _, ref := range refs[started:] {
		workers.Go(func() {
			<-begin
			errs <- recordRecentSearchItem(repo, ctx, member, ref)
		})
	}
	close(begin)
	workers.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}

	items, err := recentSearchItems(repo, ctx, member)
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
	items, err = recentSearchItems(repo, ctx, admin)
	must(t, err)
	assertRecentSearchIDs(t, items, refs[0].ID)
}
