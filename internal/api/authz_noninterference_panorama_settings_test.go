package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	querypanorama "ones.local/backend/internal/query/panorama"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

type authzPanoramaSettings struct {
	ID                string                            `json:"id"`
	Name              string                            `json:"name"`
	Revision          viewskit.PanoramaSettingsRevision `json:"revision"`
	CanEdit           bool                              `json:"canEdit"`
	Sources           []viewskit.PanoramaViewSource     `json:"sources"`
	Columns           []viewskit.PanoramaViewColumn     `json:"columns"`
	DefaultOperations *viewskit.PanoramaViewOperations  `json:"defaultOperations"`
}

type authzPanoramaSettingsPage struct {
	Items        []querypanorama.ViewItem   `json:"items"`
	ViewRevision querypanorama.ReadRevision `json:"viewRevision"`
	NextCursor   string                     `json:"nextCursor"`
}

func TestAuthorizationPanoramaSettingsHTTPHiddenDonorWritesOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	first := world.ticket("A readable settings row", "", "1", false)
	last := world.ticket("C readable settings row", "", "3", false)
	hiddenSpace := authzWorldResult(newDefinitionTestService(world.db, world.identity).CreateSpace(world.ctx, definitionActorForAPITest(t, world.admin), "Private panorama donor space")).require(t)
	hiddenWorld := world
	hiddenWorld.project = authzWorldResult(createDefinedProject(world.ctx, world.definitions, world.adminActor,
		configmodel.CreateProjectInput{Name: "Private panorama donor", SpaceID: hiddenSpace.ID},
		workItemDeliveryDefinition("world", "Private donor item", "Private donor help"))).require(t)
	hidden := hiddenWorld.ticket("B unreadable settings row", "", "2", false)
	world.http.expectProblem(http.MethodGet, "/open/v1/projects/"+hiddenWorld.project.ID+"/record-schema",
		world.reader, nil, http.StatusNotFound, "project_not_found")

	const collection, initialName, updatedName = "/open/v1/panorama-views", "Shared authoring projection", "Shared authoring projection revised"
	visibleSource := viewskit.PanoramaViewSource{ProjectID: world.project.ID, TypeID: "ticket-world"}
	hiddenSource := viewskit.PanoramaViewSource{ProjectID: hiddenWorld.project.ID, TypeID: "ticket-world",
		Filter: &viewskit.RecordQueryFilter{FieldID: "rank-world", Operator: "gte", Value: json.RawMessage("2")}}
	visibleMapping := viewskit.PanoramaViewColumnMapping{ProjectID: visibleSource.ProjectID, TypeID: visibleSource.TypeID, FieldID: "rank-world"}
	hiddenMapping := viewskit.PanoramaViewColumnMapping{ProjectID: hiddenSource.ProjectID, TypeID: hiddenSource.TypeID, FieldID: "rank-world"}
	defaults := viewskit.PanoramaViewOperations{SortColumnID: "rank", SortDirection: "asc"}
	columns := func(mappings ...viewskit.PanoramaViewColumnMapping) []viewskit.PanoramaViewColumn {
		return []viewskit.PanoramaViewColumn{{ID: "rank", Name: "Rank", Mappings: mappings}}
	}
	create := viewskit.PanoramaViewInput{
		Name: initialName, SpaceID: world.project.SpaceID, Visibility: "shared", Sort: "title_asc",
		Sources: []viewskit.PanoramaViewSource{visibleSource}, Columns: columns(visibleMapping), DefaultOperations: &defaults,
		Access: &viewskit.ViewAccessSettings{
			Mode: "space", Grants: []viewskit.ViewAccessGrant{{MemberID: world.editor.MemberID, Role: "collaborator"}},
		},
	}
	ownerBefore := configurationHTTPDecode[authzPanoramaSettings](world.http, http.MethodPost, collection, world.owner, create, http.StatusCreated)
	requireAuthzPanoramaSettings(t, ownerBefore, initialName, defaults, []viewskit.PanoramaViewSource{visibleSource}, visibleMapping)
	path := collection + "/" + ownerBefore.ID
	queryPath := path + "/records:query"
	recordsQuery := func(auth string) testworld.Query {
		return world.query(http.MethodPost, auth, "nextCursor", func(cursor string) (string, any) {
			return queryPath, querypanorama.ViewQueryInput{Limit: 1, Cursor: cursor}
		})
	}
	checkRows := func(auth, label string, want ...workitemkit.Record) ([]testworld.Response, string) {
		t.Helper()
		pages := captureAuthzWorld(t, label, recordsQuery(auth), http.StatusOK, len(want))
		var firstCursor string
		for i, page := range pages {
			var result authzPanoramaSettingsPage
			if err := json.Unmarshal(page.Body, &result); err != nil {
				t.Fatalf("%s page %d: %v", label, i+1, err)
			}
			if len(result.ViewRevision) == 0 || len(result.Items) != 1 || result.Items[0].Record.ID != want[i].ID ||
				(result.NextCursor != "") != (i+1 < len(want)) {
				t.Fatalf("%s page %d: expected record %s and appropriate continuation, got %s", label, i+1, want[i].ID, page.Body)
			}
			if i == 0 {
				firstCursor = result.NextCursor
			}
		}
		return pages, firstCursor
	}
	type observation struct {
		detail, list, rows []testworld.Response
		cursor             string
		view               authzPanoramaSettings
	}
	observe := func(auth, label string, canEdit bool) observation {
		t.Helper()
		detail := captureAuthzWorld(t, label+" detail", world.get(auth, path), http.StatusOK, 1)
		list := captureAuthzWorld(t, label+" list", world.get(auth, collection), http.StatusOK, 1)
		rows, cursor := checkRows(auth, label+" records", first, last)
		value := observation{detail: detail, list: list, rows: rows, cursor: cursor}
		if err := json.Unmarshal(detail[0].Body, &value.view); err != nil || value.view.ID != ownerBefore.ID || value.view.CanEdit != canEdit {
			t.Fatalf("%s: expected saved view and canEdit=%t, got %s (%v)", label, canEdit, detail[0].Body, err)
		}
		var catalog struct {
			Items []authzPanoramaSettings `json:"items"`
		}
		if err := json.Unmarshal(list[0].Body, &catalog); err != nil || len(catalog.Items) != 1 ||
			catalog.Items[0].ID != ownerBefore.ID || catalog.Items[0].Name != initialName {
			t.Fatalf("%s: expected the saved view in the list, got %s (%v)", label, list[0].Body, err)
		}
		return value
	}
	assertEqual := func(label string, before, after []testworld.Response) {
		t.Helper()
		if err := testworld.Equal(before, after); err != nil {
			t.Errorf("%s changed after adding the unreadable donor: %v", label, err)
		}
	}

	editorBefore := observe(world.reader, "collaborator before", true)
	requireAuthzPanoramaSettings(t, editorBefore.view, initialName, defaults, []viewskit.PanoramaViewSource{visibleSource}, visibleMapping)
	viewerBefore := observe(world.readOnly, "viewer before", false)
	checkRows(world.owner, "owner records before", first, last)
	deniedRequest := world.query(http.MethodPut, world.readOnly, "", func(string) (string, any) {
		name := updatedName
		return path, viewskit.PanoramaViewEditInput{Revision: viewerBefore.view.Revision, Name: &name}
	})
	deniedBefore := captureAuthzWorld(t, "noncollaborator edit before", deniedRequest, http.StatusForbidden, 1)

	// Publish the hidden change through the owner's real settings PUT. This
	// also advances storage revision. Only the other reader's visible scope is fixed.
	ownerSources := []viewskit.PanoramaViewSource{visibleSource, hiddenSource}
	ownerColumns := columns(visibleMapping, hiddenMapping)
	ownerWrite := viewskit.PanoramaViewEditInput{Revision: ownerBefore.Revision, Sources: &ownerSources, Columns: &ownerColumns}
	ownerAfter := configurationHTTPDecode[authzPanoramaSettings](world.http, http.MethodPut, path, world.owner, ownerWrite, http.StatusOK)
	requireAuthzPanoramaSettings(t, ownerAfter, initialName, defaults, []viewskit.PanoramaViewSource{visibleSource, hiddenSource}, visibleMapping, hiddenMapping)
	if ownerBefore.Revision == ownerAfter.Revision {
		t.Fatal("the owner revision did not advance after a change to the owner's visible settings")
	}
	checkRows(world.owner, "owner records after", first, hidden, last)

	editorAfter := observe(world.reader, "collaborator after", true)
	viewerAfter := observe(world.readOnly, "viewer after", false)
	for _, actor := range []struct {
		label, auth   string
		before, after observation
	}{{"collaborator", world.reader, editorBefore, editorAfter}, {"viewer", world.readOnly, viewerBefore, viewerAfter}} {
		assertEqual(actor.label+" detail", actor.before.detail, actor.after.detail)
		assertEqual(actor.label+" list", actor.before.list, actor.after.list)
		assertEqual(actor.label+" record pages", actor.before.rows, actor.after.rows)
		continued := recordsQuery(actor.auth)
		continued.InitialCursor = actor.before.cursor
		pages := captureAuthzWorld(t, actor.label+" original cursor after", continued, http.StatusOK, 1)
		assertEqual(actor.label+" original cursor continuation", actor.before.rows[1:], pages)
	}
	deniedAfter := captureAuthzWorld(t, "noncollaborator edit after", deniedRequest, http.StatusForbidden, 1)
	assertEqual("noncollaborator error", deniedBefore, deniedAfter)

	// The collaborator deliberately sends their pre-change revision and their
	// own visible source/mapping. Omitted hidden entries must survive the edit.
	editedSource := visibleSource
	editedSource.Filter = &viewskit.RecordQueryFilter{FieldID: "rank-world", Operator: "gte", Value: json.RawMessage("3")}
	editorName := updatedName
	editorSources := []viewskit.PanoramaViewSource{editedSource}
	editorColumns := columns(visibleMapping)
	editorWrite := viewskit.PanoramaViewEditInput{Revision: editorBefore.view.Revision, Name: &editorName,
		Sources: &editorSources, Columns: &editorColumns}
	editorSaved := configurationHTTPDecode[authzPanoramaSettings](world.http, http.MethodPut, path, world.reader, editorWrite, http.StatusOK)
	requireAuthzPanoramaSettings(t, editorSaved, updatedName, defaults, []viewskit.PanoramaViewSource{editedSource}, visibleMapping)
	if editorBefore.view.Revision == editorSaved.Revision {
		t.Fatal("a visible settings change did not advance the collaborator revision")
	}
	ownerSaved := configurationHTTPDecode[authzPanoramaSettings](world.http, http.MethodGet, path, world.owner, nil, http.StatusOK)
	requireAuthzPanoramaSettings(t, ownerSaved, updatedName, defaults, []viewskit.PanoramaViewSource{editedSource, hiddenSource}, visibleMapping, hiddenMapping)
	checkRows(world.reader, "collaborator after own source edit", last)
	checkRows(world.owner, "owner after collaborator source edit", hidden, last)
	world.http.expectProblem(http.MethodPut, path, world.reader, editorWrite, http.StatusConflict, "stale_panorama_view_revision")
	world.http.expectProblem(http.MethodPost, queryPath, world.reader, querypanorama.ViewQueryInput{Limit: 1, Cursor: editorBefore.cursor},
		http.StatusConflict, "stale_query_cursor")
}

func requireAuthzPanoramaSettings(t *testing.T, view authzPanoramaSettings, name string, defaults viewskit.PanoramaViewOperations,
	wantSources []viewskit.PanoramaViewSource, wantMappings ...viewskit.PanoramaViewColumnMapping,
) {
	t.Helper()
	if view.ID == "" || view.Name != name || !viewskit.ValidPanoramaSettingsRevision(view.Revision) || !view.CanEdit ||
		len(view.Sources) != len(wantSources) || len(view.Columns) != 1 || view.Columns[0].ID != "rank" ||
		len(view.Columns[0].Mappings) != len(wantMappings) || view.DefaultOperations == nil ||
		view.DefaultOperations.SortColumnID != defaults.SortColumnID || view.DefaultOperations.SortDirection != defaults.SortDirection {
		t.Fatalf("unexpected panorama settings or authority: %+v", view)
	}
	for _, want := range wantSources {
		if !slices.ContainsFunc(view.Sources, func(source viewskit.PanoramaViewSource) bool {
			if source.ProjectID != want.ProjectID || source.TypeID != want.TypeID {
				return false
			}
			if source.Filter == nil || want.Filter == nil {
				return source.Filter == nil && want.Filter == nil
			}
			return source.Filter.FieldID == want.Filter.FieldID && source.Filter.Operator == want.Filter.Operator &&
				bytes.Equal(source.Filter.Value, want.Filter.Value)
		}) {
			t.Fatalf("missing or changed donor %s in %+v", want.ProjectID, view.Sources)
		}
	}
	for _, want := range wantMappings {
		if !slices.Contains(view.Columns[0].Mappings, want) {
			t.Fatalf("missing column mapping for donor %s: %+v", want.ProjectID, view.Columns[0].Mappings)
		}
	}
}
