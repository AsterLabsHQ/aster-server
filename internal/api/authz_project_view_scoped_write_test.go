package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/tools/testworld"
)

func TestAuthorizationSavedViewScopedSettingsWriteOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const priorNote, nextNote = "previous private criterion", "current private criterion"
	const visibleColumn, hiddenColumn = "rank-world", "notes-world"
	criteria := func(note string) *viewscontract.RecordQueryFilter {
		t.Helper()
		return &viewscontract.RecordQueryFilter{All: []viewscontract.RecordQueryFilter{
			{FieldID: visibleColumn, Operator: "gte", Value: json.RawMessage("3")},
			{FieldID: hiddenColumn, Operator: "contains", Value: authzWorldResult(json.Marshal(note)).require(t)},
		}}
	}
	collection := "/open/v1/projects/" + world.project.ID + "/views"
	created := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPost, collection, world.owner, viewscontract.ViewInput{
		Name: "Collaborator saves scoped settings", Visibility: "shared", TypeID: "ticket-world", Mode: "list", CriteriaAudience: "project_administrators",
		Filter: criteria(priorNote), Columns: &[]string{visibleColumn, hiddenColumn},
		Access: &viewscontract.ViewAccessSettings{Mode: "project", Grants: []viewscontract.ViewAccessGrant{{MemberID: world.editor.MemberID, Role: "collaborator"}}},
	}, http.StatusCreated)
	path := collection + "/" + created.ID
	editorQuery := world.get(world.reader, path)
	before := captureAuthzWorld(t, "editor settings before hidden update", editorQuery, http.StatusOK, 1)
	var editor viewscontract.ProjectViewSettings
	if err := json.Unmarshal(before[0].Body, &editor); err != nil {
		t.Fatal(err)
	}
	if !created.CanReplaceCriteria || !created.CanQuery || !editor.CanEdit || editor.CanQuery || editor.CanReplaceCriteria ||
		!viewscontract.ValidProjectViewSettingsRevision(editor.Revision) || editor.Revision == created.Revision ||
		editor.Filter == nil || editor.Filter.FieldID != visibleColumn ||
		editor.Columns == nil || !slices.Equal(*editor.Columns, []string{visibleColumn}) {
		t.Fatalf("invalid owner/editor settings scopes: owner=%+v editor=%+v", created, editor)
	}

	ownerEdit := viewscontract.ProjectViewEditInput{ViewInput: created.ViewInput, Revision: created.Revision, ReplaceCriteria: true}
	ownerEdit.Filter = criteria(nextNote)
	changed := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPut, path, world.owner, ownerEdit, http.StatusOK)
	if changed.Revision == created.Revision {
		t.Fatal("changed criteria did not advance the owner's visible settings version")
	}
	after := captureAuthzWorld(t, "editor settings after hidden update", editorQuery, http.StatusOK, 1)
	if err := testworld.Equal(before, after); err != nil {
		t.Errorf("hidden settings changed the collaborator metadata or revision: %v", err)
	}

	edit := viewscontract.ProjectViewEditInput{ViewInput: editor.ViewInput, Revision: editor.Revision}
	edit.ReplaceCriteria = true
	denied := world.http.request(http.MethodPut, path, world.reader, edit, http.StatusForbidden)
	if !bytes.Contains(denied, []byte("project_view_criteria_forbidden")) {
		t.Fatalf("full criteria replacement did not use the explicit authorization gate: %s", denied)
	}
	edit.ReplaceCriteria = false
	edit.Name = "Renamed with the original visible token"
	saved := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPut, path, world.reader, edit, http.StatusOK)
	if saved.Name != edit.Name || saved.Revision == editor.Revision {
		t.Fatalf("visible rename did not advance scoped settings: %+v", saved)
	}
	owner := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodGet, path, world.owner, nil, http.StatusOK)
	if owner.Name != edit.Name || owner.Columns == nil || !slices.Equal(*owner.Columns, []string{visibleColumn, hiddenColumn}) ||
		owner.Filter == nil || len(owner.Filter.All) != 2 || !bytes.Equal(owner.Filter.All[1].Value, authzWorldResult(json.Marshal(nextNote)).require(t)) {
		t.Fatalf("scoped update replaced hidden columns or changed the stored query: %+v", owner)
	}

	world.http.request(http.MethodPut, path, world.reader, edit, http.StatusConflict)
	viewsSvc := newViewsTestService(world.db)
	adminActor := viewsActorForAPITest(t, world.admin)
	if err := viewsSvc.DeleteView(world.ctx, adminActor, world.project.ID, created.ID, owner.LifecycleRevision); err != nil {
		t.Fatal(err)
	}
	recycle := authzWorldResult(viewsSvc.ViewRecycleBin(world.ctx, adminActor, world.project.ID, viewscontract.RecordPageQuery{})).require(t)
	if len(recycle.Items) != 1 || recycle.Items[0].ID != created.ID {
		t.Fatalf("unexpected recycle page before restore: %+v", recycle)
	}
	authzWorldResult(viewsSvc.RestoreViewFromRecycleBin(world.ctx, adminActor, world.project.ID, created.ID, recycle.Items[0].Revision)).require(t)
	restored := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodGet, path, world.reader, nil, http.StatusOK)
	if restored.Name != saved.Name || restored.Revision == saved.Revision {
		t.Fatalf("restoration reused the active settings version: %+v", restored)
	}
	edit.ViewInput, edit.Revision = saved.ViewInput, saved.Revision
	world.http.request(http.MethodPut, path, world.reader, edit, http.StatusConflict)
}
