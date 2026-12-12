package api_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/attachmentfixture"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/testworld/searchfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestRecordVersionSearchOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	store := attachmentfixture.Open(t, nil)
	repo := projectfixture.New(db, domainworkitem.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := workItemActorForAPITest(t, admin)
	project := newSearchAcceptanceProject(t, repo, admin, "媒体检索", configmodel.ProjectDefinition{
		Roles: []configmodel.ProjectRoleDefinition{{ID: "artist", Key: "artist", Name: "美术"}},
		Types: []configmodel.ProjectWorkItemType{
			{ID: "art", Key: "art", Name: "插画", VersionedMedia: true},
			{ID: "internal", Key: "internal", Name: "内部插画", VersionedMedia: true, RoleIDs: []string{"artist"},
				MediaFieldPolicy: &configmodel.MediaFieldPolicy{ReadRoleIDs: []string{"artist"}, WriteRoleIDs: []string{"artist"}}},
		},
	})
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	scopes := []string{"work_items:read"}
	credentials := installAutomationApp(t, repo, admin, project, "检索应用", "viewer", scopes)
	app := issueReviewSubscriber(t, repo.OpenPlatform, credentials, scopes)
	public := searchFixtureRecord(t, repo, admin, project.ID, workitemkit.CreateWorkItemInput{TypeID: "art", Title: "开放画稿"})
	private := searchFixtureRecord(t, repo, admin, project.ID, workitemkit.CreateWorkItemInput{TypeID: "internal", Title: "内部画稿",
		RoleAssignments: map[string][]string{"artist": {admin.MemberID}}})
	appendVersion := func(recordID, name, description string) string {
		t.Helper()
		file := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, name+".png", []byte(name))
		v, err := repo.WorkItems.AppendRecordVersion(ctx, owner, project.ID, recordID, workitemkit.VersionInput{UploadID: file.ID, Description: description}, name)
		must(t, err)
		return v.VersionID
	}
	v1 := appendVersion(public.ID, "earlyproof", "构图参考 首轮方案")
	v2 := appendVersion(public.ID, "finalproof", "构图参考 最终方案")
	secret := appendVersion(private.ID, "privateproof", "内部画稿 保密笔记")
	search := func(actor testworld.Actor, q string, scopes ...string) searchfixture.SearchGroup {
		t.Helper()
		return querySearchWorkItems(t, repo, actor, searchfixture.GlobalSearchInput{
			Query: q, ProjectIDs: []string{project.ID}, MatchScopes: scopes,
		})
	}
	assertMatch := func(g searchfixture.SearchGroup, recordID, versionID string, number int64, scope string) {
		t.Helper()
		assertSearchItemIDs(t, g, 1, recordID)
		item := g.Items[0]
		if item.VersionID != versionID || item.VersionNo != number ||
			!strings.HasSuffix(item.APIPath, "/records/"+recordID+"/versions/"+versionID) || !slices.Contains(item.MatchedScopes, scope) {
			t.Fatalf("want exact authorized version %s in %s, got %+v", versionID, scope, item)
		}
	}
	check := func() {
		t.Helper()
		assertMatch(search(admin, "保密笔记"), private.ID, secret, 1, "version_description")
		for _, actor := range []testworld.Actor{viewer, app} {
			assertMatch(search(actor, "earlyproof"), public.ID, v1, 1, "version_filename")
			assertMatch(search(actor, "构图参考", "version_description"), public.ID, v2, 2, "version_description")
			assertMatch(search(actor, "proof", "version_filename"), public.ID, v2, 2, "version_filename")
			assertSearchItemIDs(t, search(actor, "privateproof"), 0)
			assertSearchItemIDs(t, search(actor, "保密笔记", "version_description"), 0)
			title := search(actor, "内部画稿")
			assertSearchItemIDs(t, title, 1, private.ID)
			item := title.Items[0]
			if item.VersionID != "" || item.VersionNo != 0 || strings.Contains(item.APIPath, "/versions/") ||
				!slices.Equal(item.MatchedScopes, []string{"title"}) || strings.Contains(item.Snippet.Text, "保密笔记") {
				t.Fatalf("inaccessible version leaked through title match: %+v", item)
			}
		}
	}
	check()
	_, err = db.ExecContext(ctx, `DELETE FROM search_documents WHERE tenant_id=$1 AND project_id=$2 AND fragment_kind IN ('version_filename','version_description')`, admin.TenantID, project.ID)
	must(t, err)
	assertSearchItemIDs(t, search(admin, "earlyproof"), 0)
	_, err = repo.SearchWrite.ReindexSearch(ctx, project.ID)
	must(t, err)
	check()
	must(t, repo.WorkItems.DeleteRecord(ctx, owner, project.ID, public.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, public.ID)))
	assertSearchItemIDs(t, search(admin, "earlyproof"), 0)
	_, err = repo.WorkItems.RestoreRecordFromRecycleBin(ctx, owner, project.ID, public.ID, recycleFixtureRevision(t, repo, admin, project.ID, public.ID))
	must(t, err)
	assertMatch(search(viewer, "earlyproof"), public.ID, v1, 1, "version_filename")

	// Title and version hits share the first page, forcing a count-only
	// query for the body tier. A newly appended invisible hit must not
	// change metadata, page boundaries, cursors or the total.
	const term = "分页检索"
	first := searchFixtureRecord(t, repo, admin, project.ID, workitemkit.CreateWorkItemInput{TypeID: "art", Title: term})
	second := searchFixtureRecord(t, repo, admin, project.ID, workitemkit.CreateWorkItemInput{TypeID: "art", Title: term + "后续"})
	overlap := appendVersion(first.ID, "overlap", term+"标题命中")
	exact := appendVersion(public.ID, "earlier", term)
	appendVersion(public.ID, "newer", "包含"+term+"关键字")
	paginate := func(actor testworld.Actor) []searchfixture.SearchGroup {
		t.Helper()
		input := searchfixture.GlobalSearchInput{Query: term, ProjectIDs: []string{project.ID}, Limit: 1}
		ids := []string{first.ID, second.ID, public.ID}
		versionIDs := []string{overlap, "", exact}
		numbers := []int64{1, 0, 3}
		pages := make([]searchfixture.SearchGroup, 0, len(ids))
		for i, id := range ids {
			page := querySearchWorkItems(t, repo, actor, input)
			assertSearchItemIDs(t, page, len(ids), id)
			item := page.Items[0]
			if item.VersionID != versionIDs[i] || item.VersionNo != numbers[i] || (page.NextCursor == "") != (i == len(ids)-1) {
				t.Fatalf("wrong version or cursor on page %d: %+v", i+1, page)
			}
			if i == 0 && !slices.Equal(item.MatchedScopes, []string{"title", "version_description"}) {
				t.Fatalf("missing version on title overlap: %+v", item)
			}
			if i == 2 && (item.Snippet.Text != term || len(item.Snippet.Highlights) != 1) {
				t.Fatalf("later substring match outranked exact match: %+v", item)
			}
			pages = append(pages, page)
			input.Cursors = map[string]string{searchWorkItems: page.NextCursor}
		}
		return pages
	}
	memberPages, appPages := paginate(viewer), paginate(app)
	memberTitle, appTitle := search(viewer, "内部画稿"), search(app, "内部画稿")
	appendVersion(private.ID, "unreadable", term)
	if !reflect.DeepEqual(memberPages, paginate(viewer)) || !reflect.DeepEqual(appPages, paginate(app)) ||
		!reflect.DeepEqual(memberTitle, search(viewer, "内部画稿")) || !reflect.DeepEqual(appTitle, search(app, "内部画稿")) {
		t.Fatal("hidden version changed visible search results")
	}
}
