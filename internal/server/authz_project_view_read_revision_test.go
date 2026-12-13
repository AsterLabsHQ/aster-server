package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationProjectViewCursorIgnoresProtectedSettingsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	first := world.ticket("Alpha view row", "first hidden note", "1", false)
	second := world.ticket("Beta view row", "second hidden note", "2", false)
	third := world.ticket("Gamma view row", "last hidden note", "3", false)
	inaccessible := world.ticket("Hidden supplemental row", "unreadable donor", "4", true)
	projectPath := "/open/v1/projects/" + world.project.ID
	collection := projectPath + "/views"
	observe := func(auth, viewID, cursor string) testworld.Query {
		return world.query(http.MethodPost, auth, "", func(_ string) (string, any) {
			return projectPath + "/records:query", workitemquery.RecordQueryInput{
				ViewID: viewID, TypeIDs: []string{"ticket-world"}, Sort: "title_asc", Limit: 1, Cursor: cursor,
			}
		})
	}
	page := func(response testworld.Response, id string) workitemquery.RecordQueryPage {
		t.Helper()
		var result workitemquery.RecordQueryPage
		if err := json.Unmarshal(response.Body, &result); err != nil || len(result.Items) != 1 || result.Items[0].ID != id ||
			!queryworkitem.ValidProjectViewReadRevision(result.ViewRevision) {
			t.Fatalf("unexpected saved-view result for %s: %s (%v)", id, response.Body, err)
		}
		return result
	}
	firstPage := func(auth, viewID string) testworld.Response {
		t.Helper()
		return captureAuthzWorld(t, "initial saved-view page", observe(auth, viewID, ""), http.StatusOK, 1)[0]
	}
	cursorAt := func(response testworld.Response) string {
		t.Helper()
		result := page(response, first.ID)
		raw := authzWorldResult(base64.RawURLEncoding.DecodeString(result.NextCursor)).require(t)
		var cursor struct {
			ViewRevision workitemquery.ProjectViewReadRevision `json:"viewRevision"`
		}
		if err := json.Unmarshal(raw, &cursor); err != nil || cursor.ViewRevision != result.ViewRevision {
			t.Fatalf("cursor does not carry the scoped proof: %s (%v)", raw, err)
		}
		return result.NextCursor
	}
	assertUnchanged := func(viewID string, before testworld.Response, cursor string) {
		t.Helper()
		after := firstPage(world.reader, viewID)
		if err := testworld.Equal([]testworld.Response{before}, []testworld.Response{after}); err != nil {
			t.Fatalf("protected view changes changed the query or its cursor: %v", err)
		}
		next := captureAuthzWorld(t, "original cursor still works", observe(world.reader, viewID, cursor), http.StatusOK, 1)
		page(next[0], second.ID)
	}
	assertVisibleStale := func(viewID, cursor string) {
		t.Helper()
		responses := captureAuthzWorld(t, "visible view change invalidates cursor", observe(world.reader, viewID, cursor), http.StatusConflict, 1)
		if !bytes.Contains(responses[0].Body, []byte(`"stale_query_cursor"`)) {
			t.Fatalf("visible change did not invalidate the cursor: %s", responses[0].Body)
		}
	}

	view := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, collection, world.owner, viewsmodel.ViewInput{
		Name: "Saved reference", Visibility: "shared", TypeID: "ticket-world", Mode: "list", Columns: &[]string{"rank-world"},
	}, http.StatusCreated)
	before := firstPage(world.reader, view.ID)
	cursor := cursorAt(before)
	ownerBefore := page(firstPage(world.owner, view.ID), first.ID)
	edit := viewsmodel.ProjectViewEditInput{ViewInput: view.ViewInput, Revision: view.Revision, ReplaceCriteria: true}
	edit.Columns = &[]string{"rank-world", "notes-world"}
	view = configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPut, collection+"/"+view.ID, world.owner, edit, http.StatusOK)
	ownerAfter := page(firstPage(world.owner, view.ID), first.ID)
	if ownerAfter.ViewRevision == ownerBefore.ViewRevision || !bytes.Contains(firstPage(world.owner, view.ID).Body, []byte("first hidden note")) {
		t.Fatal("the authorized owner did not see the changed saved column")
	}
	assertUnchanged(view.ID, before, cursor)
	edit.ViewInput, edit.Revision = view.ViewInput, view.Revision
	edit.Name = "A visible rename"
	world.http.request(http.MethodPut, collection+"/"+view.ID, world.owner, edit, http.StatusOK)
	assertVisibleStale(view.ID, cursor)

	fixed := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, collection, world.owner, viewsmodel.ViewInput{
		Name: "Fixed references", Visibility: "shared", TypeID: "ticket-world", Mode: "list", Scope: "fixed",
		RecordIDs: &[]string{first.ID, second.ID}, Columns: &[]string{"rank-world"},
	}, http.StatusCreated)
	before = firstPage(world.reader, fixed.ID)
	cursor = cursorAt(before)
	mutate := func(id string, add bool) {
		t.Helper()
		input := viewsmodel.FixedViewMembershipInput{Revision: fixed.MembershipRevision}
		if add {
			input.AddRecordIDs = []string{id}
		} else {
			input.RemoveRecordIDs = []string{id}
		}
		fixed = configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPatch, collection+"/"+fixed.ID+"/fixed-membership",
			world.owner, input, http.StatusOK)
	}
	ownerBefore = page(firstPage(world.owner, fixed.ID), first.ID)
	mutate(inaccessible.ID, true)
	if ownerAfter = page(firstPage(world.owner, fixed.ID), first.ID); ownerAfter.ViewRevision == ownerBefore.ViewRevision {
		t.Fatal("administrator's visible fixed membership change did not advance the query proof")
	}
	assertUnchanged(fixed.ID, before, cursor)
	mutate(inaccessible.ID, false)
	mutate(inaccessible.ID, true)
	assertUnchanged(fixed.ID, before, cursor)
	// Restoring the same readable result set does not move the page anchor.
	mutate(second.ID, false)
	mutate(second.ID, true)
	assertUnchanged(fixed.ID, before, cursor)
	mutate(third.ID, true)
	assertVisibleStale(fixed.ID, cursor)
}
