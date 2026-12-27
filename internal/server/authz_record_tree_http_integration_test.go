package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type treeHTTPPage struct {
	Rows []struct {
		Record      workitemmodel.WorkItemQuerySnapshot `json:"record"`
		Level       int                                 `json:"level"`
		ParentID    string                              `json:"parentId"`
		ChildCount  int64                               `json:"childCount"`
		HasChildren bool                                `json:"hasChildren"`
		Context     bool                                `json:"context"`
	} `json:"rows"`
	NextCursor   string                             `json:"nextCursor"`
	ViewRevision viewsquery.ProjectViewReadRevision `json:"viewRevision"`
}

func TestAuthorizationProjectAndRelatedTreeHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const kind, relation, treeID, detailID = "ticket-world", "ticket-hierarchy", "delivery-tree", "detail-delivery-tree"
	const note = "restricted-tree-column"
	projectPath := "/open/v1/projects/" + world.project.ID
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Relations = append(definition.Relations, configmodel.Relation{
		ID: relation, Name: "直属子项", ReverseName: "直属父项", SourceTypeID: kind, TargetTypeID: kind, Hierarchy: true,
	})
	definition.HierarchyTrees = []configmodel.ProjectHierarchyTree{{ID: treeID, Name: "需求树", RootTypeID: kind,
		Levels: []configmodel.ProjectHierarchyTreeLevel{{Kind: "hierarchy", TypeID: kind, RelationID: relation}}}}
	columns := []string{"rank-world", "notes-world"}
	settings := &viewsmodel.ProjectTreeViewSettings{TreeID: treeID, Depth: 2, RootSort: "title_asc", Levels: []viewsmodel.ProjectTreeViewLevel{
		{Level: 2, Sort: "title_asc", Columns: &columns},
	}}
	formIndex := slices.IndexFunc(definition.Forms, func(form configmodel.ProjectForm) bool { return form.ID == "ticket-detail" })
	if formIndex < 0 {
		t.Fatal("expected a ticket detail form")
	}
	detail := &definition.Forms[formIndex]
	fieldIDs := make([]string, 0, len(detail.Fields))
	for _, field := range detail.Fields {
		fieldIDs = append(fieldIDs, field.FieldID)
	}
	detail.DetailLayout = &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{
		ID: "tree", Name: "树", Groups: []configmodel.ProjectDetailLayoutGroup{{ID: "details", Name: "详情字段", FieldIDs: fieldIDs}},
		RelatedViews: []configmodel.ProjectDetailRelatedView{{ID: detailID, Name: "关联需求树", Mode: "tree", Tree: settings}},
	}}}
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)
	saved := viewsmodel.ViewInput{Name: "共享需求树", Visibility: "shared", TypeID: kind, Mode: "tree", Tree: settings, Columns: &columns}
	view := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, projectPath+"/views", world.owner, saved, http.StatusCreated)
	queryPath := projectPath + "/views/" + view.ID + "/records:query-tree"
	anchor := world.ticket("A visible anchor", note, "1", false)
	orphan := world.ticket("B visible root", note, "2", false)
	first := world.ticket("C visible child", note, "3", false)
	second := world.ticket("D visible child", note, "4", false)
	link := func(parent, child workitemmodel.Record) {
		t.Helper()
		world.http.request(http.MethodPost, projectPath+"/links", world.owner,
			workitemmodel.Link{RelationID: relation, SourceID: parent.ID, TargetID: child.ID}, http.StatusCreated)
	}
	link(anchor, first)
	link(anchor, second)
	anchorPath := projectPath + "/records/" + anchor.ID
	detailPath := anchorPath + "/related-views/" + detailID + ":query"
	appAuth, grantPath := installTreeReaderApplication(world)
	readTree := func(auth string) testworld.Query {
		return world.query(http.MethodPost, auth, "nextCursor", func(cursor string) (string, any) {
			return queryPath, viewsquery.TreeQuery{Limit: 1, ExpandDepth: 2, Cursor: cursor}
		})
	}
	readers := []struct {
		name  string
		query testworld.Query
		pages []testworld.Response
	}{
		{name: "member", query: readTree(world.reader)},
		{name: "application", query: readTree(appAuth)},
	}
	var appCursor string
	for i := range readers {
		reader := &readers[i]
		reader.pages = captureAuthzWorld(t, reader.name+" tree without hidden neighbors", reader.query, http.StatusOK, 2)
		for pageIndex, expectedRootID := range []string{anchor.ID, orphan.ID} {
			var page treeHTTPPage
			if err := json.Unmarshal(reader.pages[pageIndex].Body, &page); err != nil || len(page.Rows) == 0 ||
				page.Rows[0].Level != 1 || page.Rows[0].Record.ID != expectedRootID {
				t.Fatalf("%s page %d did not start with expected root %s: %s (%v)", reader.name, pageIndex+1,
					expectedRootID, reader.pages[pageIndex].Body, err)
			}
			if reader.name == "application" && pageIndex == 0 {
				appCursor = page.NextCursor
			}
		}
	}
	assertUnchanged := func(change string, secrets ...string) {
		t.Helper()
		for _, reader := range readers {
			pages := captureAuthzWorld(t, reader.name+" "+change, reader.query, http.StatusOK, 2)
			if err := testworld.Equal(reader.pages, pages); err != nil {
				t.Errorf("%s tree changed %s: %v", reader.name, change, err)
			}
			for _, page := range pages {
				for _, secret := range secrets {
					if bytes.Contains(page.Body, []byte(secret)) {
						t.Errorf("%s tree exposed %q %s", reader.name, secret, change)
					}
				}
			}
		}
	}
	hiddenParent := world.ticket("Hidden parent sentinel", note, "5", true)
	link(hiddenParent, orphan)
	assertUnchanged("after adding a hidden parent", hiddenParent.ID, note)
	hiddenChild := world.ticket("Hidden child sentinel", note, "6", true)
	link(anchor, hiddenChild)
	assertUnchanged("after adding a hidden child", hiddenParent.ID, hiddenChild.ID, note)
	firstPath := projectPath + "/records/" + first.ID
	ownerFirst := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, firstPath, world.owner, nil, http.StatusOK)
	const updatedNote = "another restricted tree column"
	updated := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodPatch, firstPath, world.owner,
		map[string]any{"revision": ownerFirst.Revision, "values": map[string]string{"notes-world": updatedNote}}, http.StatusOK)
	if updated.Revision == ownerFirst.Revision {
		t.Fatal("hidden field mutation did not advance the owner's revision")
	}
	assertUnchanged("after changing a protected field", hiddenParent.ID, hiddenChild.ID, note, updatedNote)

	type detailTreeHTTPPage struct {
		Tree           *treeHTTPPage                        `json:"tree"`
		AnchorRevision workitemmodel.WorkItemRevision       `json:"anchorRevision"`
		Items          []workitemdata.RecordRelatedViewItem `json:"items"`
	}
	anchorRevision := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, anchorPath, world.reader, nil, http.StatusOK).Revision
	anchored := configurationHTTPDecode[detailTreeHTTPPage](world.http, http.MethodPost, detailPath, world.reader,
		workitemmodel.RecordRelatedViewQuery{ExpandDepth: 1}, http.StatusOK)
	if anchored.Tree == nil || len(anchored.Tree.Rows) != 1 || anchored.Tree.Rows[0].Record.ID != anchor.ID ||
		anchored.Tree.Rows[0].ChildCount != 2 || len(anchored.Items) != 0 || anchored.AnchorRevision != anchorRevision {
		t.Fatalf("configured detail view did not expose just its authorized anchor: %+v", anchored)
	}
	input := workitemmodel.RecordRelatedViewQuery{RecordPageQuery: viewsmodel.RecordPageQuery{Limit: 1}, ParentID: anchor.ID, ParentLevel: 1}
	children := configurationHTTPDecode[detailTreeHTTPPage](world.http, http.MethodPost, detailPath, world.reader, input, http.StatusOK)
	if children.Tree == nil || len(children.Tree.Rows) != 1 || children.Tree.Rows[0].Record.ID != first.ID ||
		children.Tree.Rows[0].ParentID != anchor.ID || children.Tree.NextCursor == "" ||
		!children.Tree.Rows[0].Record.Revision.Valid() || !viewsquery.ValidProjectViewReadRevision(children.Tree.ViewRevision) {
		t.Fatalf("detail tree did not issue an authorized child cursor: %+v", children)
	}
	input.Cursor = children.Tree.NextCursor
	continued := configurationHTTPDecode[detailTreeHTTPPage](world.http, http.MethodPost, detailPath, world.reader, input, http.StatusOK)
	if continued.Tree == nil || len(continued.Tree.Rows) != 1 || continued.Tree.Rows[0].Record.ID != second.ID || continued.Tree.NextCursor != "" {
		t.Fatalf("detail continuation did not stay in the anchor's tree: %+v", continued)
	}

	appPage := configurationHTTPDecode[treeHTTPPage](world.http, http.MethodPost, queryPath, appAuth, viewsquery.TreeQuery{ExpandDepth: 2}, http.StatusOK)
	if len(appPage.Rows) != 4 || !viewsquery.ValidProjectViewReadRevision(appPage.ViewRevision) {
		t.Fatalf("application did not receive authorized shared rows: %+v", appPage)
	}
	for _, row := range appPage.Rows {
		if row.Record.ID == hiddenParent.ID || row.Record.ID == hiddenChild.ID || row.ParentID == hiddenParent.ID ||
			row.Record.Values["notes-world"] != nil || !row.Record.Revision.Valid() {
			t.Fatalf("application received an unauthorized row, field or revision: %+v", row)
		}
	}
	saved.Visibility = "private"
	private := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, projectPath+"/views", world.owner, saved, http.StatusCreated)
	world.http.expectProblem(http.MethodPost, projectPath+"/views/"+private.ID+"/records:query-tree", appAuth, viewsquery.TreeQuery{}, http.StatusNotFound, "view_not_found")
	if appCursor == "" {
		t.Fatal("application has no pre-revocation cursor")
	}
	resized := configurationHTTPDecode[treeHTTPPage](world.http, http.MethodPost, queryPath, appAuth,
		viewsquery.TreeQuery{Limit: 2, ExpandDepth: 1, Cursor: appCursor}, http.StatusOK)
	if len(resized.Rows) != 1 || resized.Rows[0].Record.ID != orphan.ID {
		t.Fatalf("changing page size and expansion lost the root cursor position: %+v", resized)
	}
	world.http.expectProblem(http.MethodPost, queryPath, appAuth,
		viewsquery.TreeQuery{Cursor: appCursor, Search: "different"}, http.StatusBadRequest, "invalid_cursor")
	world.http.expectProblem(http.MethodPost, queryPath, world.reader,
		viewsquery.TreeQuery{Cursor: appCursor}, http.StatusBadRequest, "invalid_cursor")
	world.http.expectProblem(http.MethodPost, queryPath, world.reader,
		viewsquery.TreeQuery{ParentID: first.ID, ParentLevel: 2}, http.StatusBadRequest, "invalid_tree_parent")
	world.http.request(http.MethodDelete, grantPath, world.owner, nil, http.StatusNoContent)
	world.http.expectProblem(http.MethodPost, queryPath, appAuth, viewsquery.TreeQuery{}, http.StatusNotFound, "project_not_found")
	world.http.expectProblem(http.MethodPost, queryPath, appAuth,
		viewsquery.TreeQuery{Limit: 1, ExpandDepth: 2, Cursor: appCursor}, http.StatusNotFound, "project_not_found")
}

func installTreeReaderApplication(world authzWorkItemWorld) (authorization, grantPath string) {
	world.http.t.Helper()
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	app := configurationHTTPDecode[openplatformbiz.Application](world.http, http.MethodPost, "/open/v1/applications", world.owner,
		openplatformbiz.CreateApplicationInput{Name: "树读取应用", Visibility: "private", Scopes: scopes}, http.StatusCreated)
	installation := configurationHTTPDecode[openplatformbiz.ApplicationInstallationCredential](world.http, http.MethodPost, "/open/v1/application-installations", world.owner,
		openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes}, http.StatusCreated)
	grantPath = "/open/v1/application-installations/" + installation.Installation.ID + "/projects/" + world.project.ID
	world.http.request(http.MethodPut, grantPath, world.owner, map[string]any{"role": "viewer", "automationAssign": false}, http.StatusOK)
	basic := &http.Request{Header: make(http.Header)}
	basic.SetBasicAuth(installation.ClientID, installation.ClientSecret)
	token := configurationHTTPDecode[openplatformbiz.ApplicationAccessToken](world.http, http.MethodPost, "/oauth/token", basic.Header.Get("Authorization"),
		url.Values{"grant_type": {"client_credentials"}, "scope": {scopes[0]}}, http.StatusOK)
	return "Bearer " + token.AccessToken, grantPath
}
