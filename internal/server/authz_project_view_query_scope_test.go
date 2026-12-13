package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationSavedViewPrivateCriteriaQueryNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const firstValue, secondValue = "private alpha criterion", "private beta criterion"
	first := world.ticket("Alpha visible record", firstValue, "1", false)
	second := world.ticket("Beta visible record", secondValue, "2", false)
	projectPath := "/open/v1/projects/" + world.project.ID
	view := configurationHTTPDecode[struct {
		ID string `json:"id"`
	}](world.http, http.MethodPost, projectPath+"/views", world.owner, viewsmodel.ViewInput{
		Name: "Private criteria query", Visibility: "shared", TypeID: "ticket-world", Mode: "list", CriteriaAudience: "project_administrators",
	}, http.StatusCreated)
	makeQuery := func(auth, viewID string) testworld.Query {
		return world.query(http.MethodPost, auth, "nextCursor", func(cursor string) (string, any) {
			return projectPath + "/records:query", workitemquery.RecordQueryInput{
				ViewID: viewID, TypeIDs: []string{"ticket-world"}, Sort: "title_asc", Limit: 1, Cursor: cursor,
			}
		})
	}
	requireRecord := func(page testworld.Response, want string) {
		t.Helper()
		var result workitemquery.RecordQueryPage
		if err := json.Unmarshal(page.Body, &result); err != nil || len(result.Items) != 1 || result.Items[0].ID != want {
			t.Fatalf("expected one record %q, got %s (%v)", want, page.Body, err)
		}
	}
	owner := makeQuery(world.owner, view.ID)
	reader := makeQuery(world.reader, view.ID)
	readWorld := func(label string) []testworld.Response {
		t.Helper()
		pages := captureAuthzWorld(t, label, reader, http.StatusForbidden, 1)
		if !bytes.Contains(pages[0].Body, []byte(`"project_view_query_forbidden"`)) {
			t.Fatalf("%s: wrong stable denial: %s", label, pages[0].Body)
		}
		return pages
	}
	setFilter := func(value string) {
		t.Helper()
		filter := viewsmodel.RecordQueryFilter{FieldID: "notes-world", Operator: "contains",
			Value: authzWorldResult(json.Marshal(value)).require(t)}
		raw := authzWorldResult(json.Marshal(filter)).require(t)
		result := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE project_views
			SET settings=jsonb_set(settings,'{filter}',$4::jsonb) WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			world.admin.TenantID, world.project.ID, view.ID, raw)).require(t)
		if changed := authzWorldResult(result.RowsAffected()).require(t); changed != 1 {
			t.Fatalf("fixture updated %d saved views", changed)
		}
	}

	beforeOwner := captureAuthzWorld(t, "owner of unfiltered saved view", owner, http.StatusOK, 2)
	requireRecord(beforeOwner[0], first.ID)
	requireRecord(beforeOwner[1], second.ID)
	without := readWorld("no saved criterion")
	setFilter(firstValue)
	requireRecord(captureAuthzWorld(t, "owner sees matches for the first private criterion", owner, http.StatusOK, 1)[0], first.ID)
	firstPrivate := readWorld("first private saved criterion")
	setFilter(secondValue)
	requireRecord(captureAuthzWorld(t, "owner sees matches for the second private criterion", owner, http.StatusOK, 1)[0], second.ID)
	secondPrivate := readWorld("second private saved criterion")

	visible := captureAuthzWorld(t, "ad hoc query keeps both authorized rows", makeQuery(world.reader, ""), http.StatusOK, 2)
	requireRecord(visible[0], first.ID)
	requireRecord(visible[1], second.ID)

	command := viewsmodel.ViewInput{Name: "Criteria usable by readers", Visibility: "shared", TypeID: "ticket-world", Mode: "list",
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "notes-world", Operator: "contains", Value: authzWorldResult(json.Marshal(firstValue)).require(t)}}
	rejected := world.http.request(http.MethodPost, projectPath+"/views", world.owner, command, http.StatusBadRequest)
	if !bytes.Contains(rejected, []byte(`"project_view_criteria_audience_conflict"`)) {
		t.Fatalf("a shared reader audience accepted a protected predicate: %s", rejected)
	}
	command.Filter = &viewsmodel.RecordQueryFilter{FieldID: "rank-world", Operator: "gte", Value: json.RawMessage("2")}
	public := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, projectPath+"/views", world.owner, command, http.StatusCreated)
	publicPath := projectPath + "/views/" + public.ID
	settings := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodGet, publicPath, world.reader, nil, http.StatusOK)
	if !settings.CanQuery || settings.CriteriaAudience != "view_readers" {
		t.Fatalf("the reader's query capability did not reflect the stored audience: %+v", settings)
	}
	requireRecord(captureAuthzWorld(t, "reader executes the public stored filter", makeQuery(world.reader, public.ID), http.StatusOK, 1)[0], second.ID)
	if err := testworld.Equal(firstPrivate, secondPrivate); err != nil {
		t.Errorf("changes to an unreadable saved operand changed the reader's pages: %v", err)
	}
	if err := testworld.Equal(without, firstPrivate); err != nil {
		t.Errorf("existence of an unreadable saved criterion changed the reader's pages: %v", err)
	}
}
