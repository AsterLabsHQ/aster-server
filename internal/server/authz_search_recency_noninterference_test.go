package server_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestSearchRecencyIgnoresHiddenWorkItemEditsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const queryText = "搜索时间隔离"
	first := world.ticket(queryText+" 甲", "hidden before", "1", false)
	second := world.ticket(queryText+" 乙", "", "2", false)
	world.http.request(http.MethodPost, "/open/v1/me/recent-items", world.reader,
		searchbiz.RecentSearchItemRef{Kind: "work_item", ProjectID: world.project.ID, ID: first.ID}, http.StatusNoContent)
	var cut time.Time
	if err := world.db.QueryRowContext(world.ctx, `SELECT max(updated_at)+interval '1 microsecond' FROM records
		WHERE (tenant_id,project_id)=($1,$2) AND id IN ($3,$4)`,
		world.admin.TenantID, world.project.ID, first.ID, second.ID).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	search := func(auth string, from, to *time.Time) testworld.Query {
		return world.query(http.MethodPost, auth, "groups.0.nextCursor", func(cursor string) (string, any) {
			input := searchquery.GlobalSearchInput{
				Query: queryText, Categories: []string{querysearch.SearchWorkItems}, ProjectIDs: []string{world.project.ID},
				MatchScopes: []string{"title"}, UpdatedFrom: from, UpdatedTo: to, Limit: 1,
			}
			if cursor != "" {
				input.Cursors = map[string]string{querysearch.SearchWorkItems: cursor}
			}
			return "/open/v1/search", input
		})
	}
	assertPage := func(name string, response testworld.Response, wantTotal int, firstID string) {
		t.Helper()
		var result searchquery.GlobalSearchResult
		if err := json.Unmarshal(response.Body, &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Groups) != 1 {
			t.Fatalf("%s: expected a work-item group, got %s", name, response.Body)
		}
		group := result.Groups[0]
		if group.Total == nil || *group.Total != wantTotal || group.TotalIsLowerBound ||
			(firstID != "" && (len(group.Items) != 1 || group.Items[0].ID != firstID)) ||
			(firstID == "" && len(group.Items) != 0) {
			t.Fatalf("%s: unexpected work-item page %s", name, response.Body)
		}
	}
	cases := []struct {
		name   string
		query  testworld.Query
		pages  int
		before []testworld.Response
	}{
		{"rank and exact continuation", search(world.reader, nil, nil), 2, nil},
		{"updated from and exact total", search(world.reader, &cut, nil), 1, nil},
		{"updated to and exact total", search(world.reader, nil, &cut), 2, nil},
		{"title suggestions", world.get(world.reader, "/open/v1/search:suggest?q="+url.QueryEscape(queryText)), 1, nil},
		{"recent work item timestamp", world.get(world.reader, "/open/v1/me/recent-items"), 1, nil},
		{"empty suggestions with recent work item", world.get(world.reader, "/open/v1/search:suggest?q="), 1, nil},
	}
	for i := range cases {
		test := &cases[i]
		test.before = captureAuthzWorld(t, test.name+" before", test.query, http.StatusOK, test.pages)
	}
	assertPage("baseline newer work item first", cases[0].before[0], 2, second.ID)
	assertPage("nothing within baseline lower bound", cases[1].before[0], 0, "")
	assertPage("both items within baseline upper bound", cases[2].before[0], 2, second.ID)

	path := "/open/v1/projects/" + world.project.ID + "/records/" + first.ID
	beforePatch := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, path, world.owner, nil, http.StatusOK)
	world.http.request(http.MethodPatch, path, world.owner,
		workitembiz.UpdateWorkItemInput{Revision: beforePatch.Revision, Values: map[string]json.RawMessage{"notes-world": json.RawMessage(`"hidden after"`)}},
		http.StatusOK)

	var privateAt time.Time
	var privateRevision int64
	if err := world.db.QueryRowContext(world.ctx, `SELECT updated_at,revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		world.admin.TenantID, world.project.ID, first.ID).Scan(&privateAt, &privateRevision); err != nil {
		t.Fatal(err)
	}
	if privateAt.Before(cut) || privateRevision <= first.Revision {
		t.Fatalf("the hidden edit did not change the original time/version source: %s, %d", privateAt, privateRevision)
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			after := captureAuthzWorld(t, test.name+" after", test.query, http.StatusOK, test.pages)
			if err := testworld.Equal(test.before, after); err != nil {
				t.Fatal(err)
			}
		})
	}
	ownerRank := captureAuthzWorld(t, "authorized edit moves its item first", search(world.owner, nil, nil), http.StatusOK, 2)
	assertPage("owner rank", ownerRank[0], 2, first.ID)
	ownerNewer := captureAuthzWorld(t, "authorized edit qualifies for updatedFrom", search(world.owner, &cut, nil), http.StatusOK, 1)
	assertPage("owner effective date", ownerNewer[0], 1, first.ID)
}
