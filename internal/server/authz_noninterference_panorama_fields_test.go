package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationPanoramaProtectedFieldMappingHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const protectedValue = "Protected note value"
	record := world.ticket("Readable panorama donor row", protectedValue, "7", false)
	recordPath := "/open/v1/projects/" + world.project.ID + "/records/" + record.ID
	editorRecord := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, recordPath, world.reader, nil, http.StatusOK)
	ownerRecord := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, recordPath, world.owner, nil, http.StatusOK)
	ownerNote := authzWorldResult(json.Marshal(protectedValue)).require(t)
	if editorRecord.ID != record.ID || string(editorRecord.Values["rank-world"]) != "7" ||
		editorRecord.Values["notes-world"] != nil || !bytes.Equal(ownerRecord.Values["notes-world"], ownerNote) {
		t.Fatalf("fixture requires one readable row with a protected note, editor values %v, owner values %v", editorRecord.Values, ownerRecord.Values)
	}

	const collection, initialName, renamed = "/open/v1/panorama-views", "Readable donor projection", "Renamed readable donor projection"
	source := viewsmodel.PanoramaViewSource{ProjectID: world.project.ID, TypeID: "ticket-world"}
	makeColumn := func(id, name, field string) viewsmodel.PanoramaViewColumn {
		return viewsmodel.PanoramaViewColumn{ID: id, Name: name, Mappings: []viewsmodel.PanoramaViewColumnMapping{
			{ProjectID: source.ProjectID, TypeID: source.TypeID, FieldID: field},
		}}
	}
	publicColumn := makeColumn("rank", "Rank", "rank-world")
	protectedColumn := makeColumn("private-notes", "Private notes", "notes-world")
	type viewSettings struct {
		ID       string                              `json:"id"`
		Name     string                              `json:"name"`
		Revision viewsmodel.PanoramaSettingsRevision `json:"revision"`
		CanEdit  bool                                `json:"canEdit"`
		Sources  []viewsmodel.PanoramaViewSource     `json:"sources"`
		Columns  []viewsmodel.PanoramaViewColumn     `json:"columns"`
	}
	checkView := func(view viewSettings, name string, columns ...viewsmodel.PanoramaViewColumn) {
		t.Helper()
		if view.Name != name || !view.CanEdit || !viewsmodel.ValidPanoramaSettingsRevision(view.Revision) ||
			len(view.Sources) != 1 || view.Sources[0].ProjectID != source.ProjectID || view.Sources[0].TypeID != source.TypeID ||
			len(view.Columns) != len(columns) {
			t.Fatalf("expected named view %q to retain its readable donor and %d columns, got %+v", name, len(columns), view)
		}
		for _, want := range columns {
			if !slices.ContainsFunc(view.Columns, func(column viewsmodel.PanoramaViewColumn) bool {
				return column.ID == want.ID && column.Name == want.Name && slices.Equal(column.Mappings, want.Mappings)
			}) {
				t.Fatalf("missing or modified column %s in %+v", want.ID, view.Columns)
			}
		}
	}
	create := viewsmodel.PanoramaViewInput{
		Name: initialName, SpaceID: world.project.SpaceID, Visibility: "shared", Sort: "title_asc",
		Sources: []viewsmodel.PanoramaViewSource{source}, Columns: []viewsmodel.PanoramaViewColumn{publicColumn},
		Access: &viewsmodel.ViewAccessSettings{
			Mode: "space", Grants: []viewsmodel.ViewAccessGrant{{MemberID: world.editor.MemberID, Role: "collaborator"}},
		},
	}
	created := configurationHTTPDecode[viewSettings](world.http, http.MethodPost, collection, world.owner, create, http.StatusCreated)
	checkView(created, initialName, publicColumn)
	path := collection + "/" + created.ID
	queryPath := path + "/records:query"
	observeRows := func(auth, label string, protected bool) []testworld.Response {
		t.Helper()
		query := world.query(http.MethodPost, auth, "nextCursor", func(cursor string) (string, any) {
			return queryPath, panoramaquery.ViewQueryInput{Limit: 1, Cursor: cursor}
		})
		pages := captureAuthzWorld(t, label, query, http.StatusOK, 1)
		var response struct {
			Items []panoramaquery.ViewItem `json:"items"`
		}
		if err := json.Unmarshal(pages[0].Body, &response); err != nil || len(response.Items) != 1 ||
			response.Items[0].Record.ID != record.ID || response.Items[0].DisplayValues[publicColumn.ID] != "7" {
			t.Fatalf("%s: expected readable donor record and rank, got %s (%v)", label, pages[0].Body, err)
		}
		value, hasProtected := response.Items[0].Record.Values[protectedColumn.ID]
		if hasProtected != protected || (protected && !bytes.Equal(value, ownerNote)) {
			t.Fatalf("%s: unexpected protected mapped value: %s", label, pages[0].Body)
		}
		return pages
	}
	editorQuery := world.get(world.reader, path)
	before := captureAuthzWorld(t, "collaborator before protected mapping", editorQuery, http.StatusOK, 1)
	var editorBefore viewSettings
	if err := json.Unmarshal(before[0].Body, &editorBefore); err != nil {
		t.Fatal(err)
	}
	checkView(editorBefore, initialName, publicColumn)
	rowsBefore := observeRows(world.reader, "collaborator rows before protected mapping", false)

	protectedColumn.ID = ""
	ownerColumns := []viewsmodel.PanoramaViewColumn{publicColumn, protectedColumn}
	ownerWrite := viewsmodel.PanoramaViewEditInput{Revision: created.Revision, Columns: &ownerColumns}
	configurationHTTPDecode[viewSettings](world.http, http.MethodPut, path, world.owner, ownerWrite, http.StatusOK)
	ownerMapped := configurationHTTPDecode[viewSettings](world.http, http.MethodGet, path, world.owner, nil, http.StatusOK)
	for _, column := range ownerMapped.Columns {
		if column.Name == protectedColumn.Name {
			protectedColumn.ID = column.ID
		}
	}
	if !workitemmodel.ValidWorkItemID(protectedColumn.ID) {
		t.Fatalf("new column did not receive a system UUIDv7: %+v", ownerMapped.Columns)
	}
	checkView(ownerMapped, initialName, publicColumn, protectedColumn)
	observeRows(world.owner, "owner sees the stored protected mapping", true)
	after := captureAuthzWorld(t, "collaborator after protected mapping", editorQuery, http.StatusOK, 1)
	rowsAfter := observeRows(world.reader, "collaborator rows after protected mapping", false)
	if err := testworld.Equal(before, after); err != nil {
		t.Errorf("protected mapping changed the collaborator view definition: %v", err)
	}
	if err := testworld.Equal(rowsBefore, rowsAfter); err != nil {
		t.Errorf("protected mapping changed the collaborator's record query: %v", err)
	}

	name := renamed
	editorWrite := viewsmodel.PanoramaViewEditInput{Revision: editorBefore.Revision, Name: &name}
	editorSaved := configurationHTTPDecode[viewSettings](world.http, http.MethodPut, path, world.reader, editorWrite, http.StatusOK)
	checkView(editorSaved, renamed, publicColumn)
	ownerSaved := configurationHTTPDecode[viewSettings](world.http, http.MethodGet, path, world.owner, nil, http.StatusOK)
	checkView(ownerSaved, renamed, publicColumn, protectedColumn)
	observeRows(world.owner, "owner still sees the protected mapping after the collaborator rename", true)
}
