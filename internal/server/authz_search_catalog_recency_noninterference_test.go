package server_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestSearchCatalogRecencyIgnoresHiddenViewWritesOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const term = "目录搜索授权时钟"
	const panoramaCollection = "/open/v1/panorama-views"
	viewCollection := "/open/v1/projects/" + world.project.ID + "/views"
	view := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, viewCollection, world.owner, viewsmodel.ViewInput{
		Name: term + " 项目视图", Visibility: "shared", TypeID: "ticket-world", Mode: "list",
		Columns: &[]string{"rank-world"},
	}, http.StatusCreated)
	visibleSource := viewsmodel.PanoramaViewSource{ProjectID: world.project.ID, TypeID: "ticket-world"}
	panorama := configurationHTTPDecode[authzPanoramaSettings](world.http, http.MethodPost, panoramaCollection, world.owner, viewsmodel.PanoramaViewInput{
		Name: term + " 空间全景", SpaceID: world.project.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{visibleSource},
	}, http.StatusCreated)
	viewPath, panoramaPath := viewCollection+"/"+view.ID, panoramaCollection+"/"+panorama.ID
	for _, ref := range []searchbiz.RecentSearchItemRef{
		{Kind: "view", ID: view.ID, ProjectID: world.project.ID},
		{Kind: "view", ID: panorama.ID},
	} {
		world.http.request(http.MethodPost, "/open/v1/me/recent-items", world.reader, ref, http.StatusNoContent)
	}

	var cutoff time.Time
	if err := world.db.QueryRowContext(world.ctx, "SELECT GREATEST("+
		"(SELECT updated_at FROM project_views WHERE (tenant_id,project_id,id)=($1,$2,$3)),"+
		"(SELECT updated_at FROM panorama_views WHERE (tenant_id,id)=($1,$4)))+interval '1 microsecond'",
		world.admin.TenantID, world.project.ID, view.ID, panorama.ID).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	search := func(from, to *time.Time) testworld.Query {
		return world.query(http.MethodPost, world.reader, "groups.0.nextCursor", func(cursor string) (string, any) {
			input := searchquery.GlobalSearchInput{
				Query: term, Categories: []string{querysearch.SearchViews}, SpaceIDs: []string{world.project.SpaceID},
				Limit: 1, UpdatedFrom: from, UpdatedTo: to,
			}
			if cursor != "" {
				input.Cursors = map[string]string{querysearch.SearchViews: cursor}
			}
			return "/open/v1/search", input
		})
	}
	assertGroup := func(response testworld.Response, total int, firstID string) {
		t.Helper()
		var result searchquery.GlobalSearchResult
		if err := json.Unmarshal(response.Body, &result); err != nil || len(result.Groups) != 1 {
			t.Fatalf("expected one view search group, got %s (%v)", response.Body, err)
		}
		group := result.Groups[0]
		if group.Total == nil || *group.Total != total || group.TotalIsLowerBound ||
			(firstID == "" && len(group.Items) != 0) || (firstID != "" && (len(group.Items) != 1 || group.Items[0].ID != firstID)) {
			t.Fatalf("unexpected view search page: %s", response.Body)
		}
	}
	tests := []struct {
		name   string
		query  testworld.Query
		pages  int
		before []testworld.Response
	}{
		{"view order and cursor", search(nil, nil), 2, nil},
		{"lower time boundary", search(&cutoff, nil), 1, nil},
		{"upper time boundary", search(nil, &cutoff), 2, nil},
		{"recent view clocks", world.get(world.reader, "/open/v1/me/recent-items"), 1, nil},
	}
	for i := range tests {
		test := &tests[i]
		test.before = captureAuthzWorld(t, test.name+" before", test.query, http.StatusOK, test.pages)
	}
	assertGroup(tests[0].before[0], 2, panorama.ID)
	assertGroup(tests[0].before[1], 2, view.ID)
	assertGroup(tests[1].before[0], 0, "")
	var recent struct {
		Items []searchquery.RecentSearchItem `json:"items"`
	}
	recentBody := tests[3].before[0].Body
	if err := json.Unmarshal(recentBody, &recent); err != nil || len(recent.Items) != 2 ||
		recent.Items[0].ID != panorama.ID || recent.Items[1].ID != view.ID {
		t.Fatalf("expected both recent views in access order, got %s (%v)", recentBody, err)
	}

	edit := viewsmodel.ProjectViewEditInput{ViewInput: view.ViewInput, Revision: view.Revision, ReplaceCriteria: true}
	edit.Columns = &[]string{"rank-world", "notes-world"}
	edited := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPut, viewPath, world.owner, edit, http.StatusOK)
	if edited.Revision == view.Revision {
		t.Fatal("owner did not observe the changed column")
	}
	hiddenSpace := authzWorldResult(newDefinitionTestService(world.db, world.identity).CreateSpace(world.ctx, definitionActorForAPITest(t, world.admin), "Unshared catalog donor space")).require(t)
	hiddenProject := authzWorldResult(createDefinedProject(world.ctx, world.definitions, world.adminActor,
		configmodel.CreateProjectInput{Name: "Unshared catalog donor", SpaceID: hiddenSpace.ID},
		workItemDeliveryDefinition("world", "Unshared work item", "Unshared help"))).require(t)
	world.http.expectProblem(http.MethodGet, "/open/v1/projects/"+hiddenProject.ID+"/record-schema",
		world.reader, nil, http.StatusNotFound, "project_not_found")
	newSources := []viewsmodel.PanoramaViewSource{visibleSource, {ProjectID: hiddenProject.ID, TypeID: "ticket-world"}}
	panoramaAfter := configurationHTTPDecode[authzPanoramaSettings](world.http, http.MethodPut, panoramaPath, world.owner,
		viewsmodel.PanoramaViewEditInput{Revision: panorama.Revision, Sources: &newSources}, http.StatusOK)
	if panoramaAfter.Revision == panorama.Revision || len(panoramaAfter.Sources) != 2 {
		t.Fatal("owner did not observe the added private source")
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			after := captureAuthzWorld(t, test.name+" after", test.query, http.StatusOK, test.pages)
			if err := testworld.Equal(test.before, after); err != nil {
				t.Fatal(err)
			}
		})
	}

	renamed := term + " 公开改名"
	world.http.request(http.MethodPut, panoramaPath, world.owner,
		viewsmodel.PanoramaViewEditInput{Revision: panoramaAfter.Revision, Name: &renamed}, http.StatusOK)
	afterRename := captureAuthzWorld(t, "public title change advances search clock", search(&cutoff, nil), http.StatusOK, 1)
	assertGroup(afterRename[0], 1, panorama.ID)
}
