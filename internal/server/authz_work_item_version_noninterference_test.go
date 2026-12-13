package server_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type recordLinkHTTPPage struct {
	workitembiz.RecordLinkPage
	Items []recordLinkHTTPItem `json:"items"`
}

type recordLinkHTTPItem struct {
	workitembiz.RecordLinkItem
	Record struct {
		workitembiz.RecordLinkEndpoint
		Revision workitembiz.WorkItemRevision `json:"revision"`
	} `json:"record"`
}

func TestWorkItemRevisionCoreHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	draft := world.http.definitionDraft(world.owner, world.project.ID)
	projectDefinition := draft.read().Configuration
	kindID := projectDefinition.Types[0].ID
	relation := configmodel.Relation{ID: "revision-peers", Name: "Related", ReverseName: "Related from", SourceTypeID: kindID, TargetTypeID: kindID}
	projectDefinition.Relations = append(projectDefinition.Relations, relation)
	draft.publish(draft.save(projectDefinition))
	first := world.ticket("Visible revision target", "private first", "1", false)
	second := world.ticket("Visible revision peer", "", "2", false)
	projectPath := "/open/v1/projects/" + world.project.ID
	itemPath := projectPath + "/records/" + first.ID
	ownerView := authzImportDecode[workitembiz.WorkItemSnapshot](t, world.get(world.owner, itemPath), http.StatusOK)
	world.http.request(http.MethodPatch, itemPath, world.owner, map[string]any{
		"revision": ownerView.Revision, "assigneeIds": []string{world.editor.MemberID},
	}, http.StatusOK)
	authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID,
		workitemmodel.Link{RelationID: relation.ID, SourceID: second.ID, TargetID: first.ID})).require(t)
	authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID,
		workitemmodel.Link{RelationID: relation.ID, SourceID: first.ID, TargetID: second.ID})).require(t)

	itemQuery := world.get(world.reader, itemPath)
	recordsQuery := world.query(http.MethodGet, world.reader, "nextCursor", func(cursor string) (string, any) {
		return projectPath + "/records?limit=1&sort=title_desc&cursor=" + url.QueryEscape(cursor), nil
	})
	listQuery := world.query(http.MethodPost, world.reader, "nextCursor", func(cursor string) (string, any) {
		return projectPath + "/records:query", workitemquery.RecordQueryInput{FieldIDs: &[]string{}, Limit: 1, Cursor: cursor, Sort: "title_desc"}
	})
	crossSortedQuery := world.query(http.MethodPost, world.reader, "nextCursor", func(cursor string) (string, any) {
		return "/open/v1/records:query", workitemquery.CrossProjectRecordQueryInput{
			Projects: []workitemquery.CrossRecordProjectQuery{{ProjectID: world.project.ID, Query: workitemquery.RecordQueryInput{FieldIDs: &[]string{}}}},
			Sort:     &workitemquery.CrossProjectRecordSort{FieldKey: "priority-world", FieldKind: "number", Direction: "asc"},
			Limit:    1, Cursor: cursor,
		}
	})
	crossSortedBefore := captureAuthzWorld(t, "sorted work item query", crossSortedQuery, http.StatusOK, 2)
	detailBefore := captureAuthzWorld(t, "visible item", itemQuery, http.StatusOK, 1)
	recordsBefore := captureAuthzWorld(t, "project work item list", recordsQuery, http.StatusOK, 2)
	listBefore := captureAuthzWorld(t, "sparse work item query", listQuery, http.StatusOK, 2)
	workspaceQuery := world.get(world.reader, projectPath+"/workspace")
	myWorkQuery := world.get(world.reader, "/open/v1/my-work")
	linksQuery := world.query(http.MethodGet, world.reader, "nextCursor", func(cursor string) (string, any) {
		return projectPath + "/records/" + second.ID + "/links?limit=1&cursor=" + url.QueryEscape(cursor), nil
	})
	workspaceBefore := captureAuthzWorld(t, "workspace before hidden patch", workspaceQuery, http.StatusOK, 1)
	myWorkBefore := captureAuthzWorld(t, "my-work before hidden patch", myWorkQuery, http.StatusOK, 1)
	linksBefore := captureAuthzWorld(t, "links before hidden patch", linksQuery, http.StatusOK, 2)
	decode := func(raw []byte) workitembiz.WorkItemSnapshot {
		t.Helper()
		var result workitembiz.WorkItemSnapshot
		if err := json.Unmarshal(raw, &result); err != nil || !result.Revision.Valid() {
			t.Fatalf("invalid visible work item revision: %v, %s", err, raw)
		}
		return result
	}
	initial := decode(detailBefore[0].Body)
	var assigned struct {
		Items []struct {
			Record workitembiz.WorkItemSnapshot
		}
	}
	if err := json.Unmarshal(myWorkBefore[0].Body, &assigned); err != nil || len(assigned.Items) != 1 ||
		assigned.Items[0].Record.ID != first.ID || assigned.Items[0].Record.Revision != initial.Revision {
		t.Fatalf("my-work did not return the assigned work item with its scoped revision: %v, %s", err, myWorkBefore[0].Body)
	}
	directions := map[string]bool{}
	for _, response := range linksBefore {
		var links recordLinkHTTPPage
		if err := json.Unmarshal(response.Body, &links); err != nil || len(links.Items) != 1 ||
			links.Items[0].Record.ID != first.ID || links.Items[0].Record.Revision != initial.Revision {
			t.Fatalf("link page did not return the peer with its scoped revision: %v, %s", err, response.Body)
		}
		directions[links.Items[0].Direction] = true
	}
	if !directions["inbound"] || !directions["outbound"] {
		t.Fatalf("link pages lost a direction: %v", directions)
	}
	for i, id := range []string{first.ID, second.ID} {
		var records workitemquery.RecordQueryPage
		if err := json.Unmarshal(recordsBefore[i].Body, &records); err != nil || len(records.Items) != 1 || records.Items[0].ID != id {
			t.Fatalf("project list page %d did not return %s: %v, %s", i+1, id, err, recordsBefore[i].Body)
		}
	}
	var page workitemquery.RecordQueryPage
	if err := json.Unmarshal(listBefore[0].Body, &page); err != nil || len(page.Items) != 1 ||
		page.Items[0].ID != first.ID || string(page.Items[0].WorkItemRevision) != string(initial.Revision) {
		t.Fatalf("sparse query and detail issued different revision scopes: %v, %s", err, listBefore[0].Body)
	}
	var sortedPage workitemquery.CrossProjectRecordQueryPage
	if err := json.Unmarshal(crossSortedBefore[0].Body, &sortedPage); err != nil || len(sortedPage.Items) != 1 ||
		sortedPage.Items[0].ID != first.ID || string(sortedPage.Items[0].WorkItemRevision) != string(initial.Revision) || sortedPage.NextCursor == "" {
		t.Fatalf("cross-project sorted query and detail issued different preconditions: %v, %s", err, crossSortedBefore[0].Body)
	}
	if _, leaked := initial.Values["notes-world"]; leaked {
		t.Fatal("reader has access to the test's hidden field")
	}
	owner := decode(world.http.request(http.MethodGet, itemPath, world.owner, nil, http.StatusOK))
	patch := func(auth string, revision any, payloadKey string, payload any, status int) []byte {
		t.Helper()
		return world.http.request(http.MethodPatch, itemPath, auth, map[string]any{
			"revision": revision, payloadKey: payload,
		}, status)
	}
	checkCode := func(body []byte, expected string) {
		t.Helper()
		var problem struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &problem); err != nil || problem.Code != expected {
			t.Fatalf("wanted %q, got %s (%v)", expected, body, err)
		}
	}
	hidden := decode(patch(world.owner, owner.Revision, "values", map[string]string{"notes-world": "private replacement"}, http.StatusOK))
	if hidden.Revision == owner.Revision {
		t.Fatal("the edit did not change the authorized owner's revision")
	}
	detailAfter := captureAuthzWorld(t, "after hidden patch detail", itemQuery, http.StatusOK, 1)
	if err := testworld.Equal(detailBefore, detailAfter); err != nil {
		t.Fatal(err)
	}
	queryAfter := captureAuthzWorld(t, "after hidden patch query", listQuery, http.StatusOK, 2)
	if err := testworld.Equal(listBefore, queryAfter); err != nil {
		t.Fatal(err)
	}
	recordsAfter := captureAuthzWorld(t, "after hidden patch project work item list", recordsQuery, http.StatusOK, 2)
	if err := testworld.Equal(recordsBefore, recordsAfter); err != nil {
		t.Fatal(err)
	}

	crossSortedAfter := captureAuthzWorld(t, "after hidden patch sorted query", crossSortedQuery, http.StatusOK, 2)
	if err := testworld.Equal(crossSortedBefore, crossSortedAfter); err != nil {
		t.Fatal(err)
	}
	workspaceAfter := captureAuthzWorld(t, "after hidden patch workspace", workspaceQuery, http.StatusOK, 1)
	if err := testworld.Equal(workspaceBefore, workspaceAfter); err != nil {
		t.Fatal(err)
	}
	myWorkAfter := captureAuthzWorld(t, "after hidden patch my-work", myWorkQuery, http.StatusOK, 1)
	if err := testworld.Equal(myWorkBefore, myWorkAfter); err != nil {
		t.Fatal(err)
	}
	linksAfter := captureAuthzWorld(t, "after hidden patch links", linksQuery, http.StatusOK, 2)
	if err := testworld.Equal(linksBefore, linksAfter); err != nil {
		t.Fatal(err)
	}
	var workspacePayload map[string]json.RawMessage
	if err := json.Unmarshal(workspaceAfter[0].Body, &workspacePayload); err != nil {
		t.Fatal(err)
	}
	workspaceKeys := []string{"project", "role", "configRevision", "types", "modules", "relations", "definition"}
	if len(workspacePayload) != len(workspaceKeys) {
		t.Fatalf("unexpected workspace payload: %s", workspaceAfter[0].Body)
	}
	for _, key := range workspaceKeys {
		if _, ok := workspacePayload[key]; !ok {
			t.Fatalf("workspace omitted %s: %s", key, workspaceAfter[0].Body)
		}
	}

	checkCode(patch(world.reader, owner.Revision, "values", map[string]string{"notes-world": "attempt"}, http.StatusForbidden), "field_write_forbidden")
	checkCode(patch(world.reader, owner.Revision, "title", first.Title, http.StatusConflict), "stale_revision")
	world.http.request(http.MethodPatch, projectPath+"/records/"+second.ID, world.reader,
		map[string]any{"revision": initial.Revision, "title": second.Title}, http.StatusConflict)
	invalid := patch(world.reader, first.Revision, "title", first.Title, http.StatusBadRequest)
	if strings.Contains(string(invalid), "stale_revision") {
		t.Fatal("wire format validation sent a raw numeric version to CAS")
	}

	// The reader can still use the pre-hidden-edit token. After a visible title
	// is changed and reverted, its original token must no longer be accepted.
	visible := decode(patch(world.reader, initial.Revision, "title", "Temporary visible title", http.StatusOK))
	restored := decode(patch(world.reader, visible.Revision, "title", first.Title, http.StatusOK))
	if visible.Revision == initial.Revision || restored.Revision == initial.Revision {
		t.Fatal("a visible move or revert reused the old generation")
	}
	checkCode(patch(world.reader, initial.Revision, "title", first.Title, http.StatusConflict), "stale_revision")
	fieldChanged := decode(patch(world.reader, restored.Revision, "values", map[string]int{"rank-world": 4}, http.StatusOK))
	fieldReverted := decode(patch(world.reader, fieldChanged.Revision, "values", map[string]int{"rank-world": 1}, http.StatusOK))
	if fieldReverted.Revision == restored.Revision {
		t.Fatal("visible field ABA reused the old revision")
	}
	checkCode(patch(world.reader, restored.Revision, "title", first.Title, http.StatusConflict), "stale_revision")
	staleSorted := crossSortedQuery
	staleSorted.InitialCursor = sortedPage.NextCursor
	oldContinuation := captureAuthzWorld(t, "old sorted continuation after visible field ABA", staleSorted, http.StatusConflict, 1)
	checkCode(oldContinuation[0].Body, "stale_query_cursor")
	current := decode(world.http.request(http.MethodGet, itemPath, world.owner, nil, http.StatusOK))
	if string(current.Values["notes-world"]) != `"private replacement"` {
		t.Fatalf("a scoped update overwrote private persisted state: %s", current.Values["notes-world"])
	}

	for _, membership := range []struct {
		key           string
		assign, clear any
	}{
		{"assigneeIds", []string{world.editor.MemberID}, []string{}},
		{"roleAssignments", map[string][]string{"review-lead": {world.editor.MemberID}}, map[string][]string{}},
	} {
		original := current.Revision
		assigned := decode(patch(world.owner, original, membership.key, membership.assign, http.StatusOK))
		current = decode(patch(world.owner, assigned.Revision, membership.key, membership.clear, http.StatusOK))
		if current.Revision == original {
			t.Fatalf("%s assignment ABA reused the old revision", membership.key)
		}
		checkCode(patch(world.owner, original, "title", first.Title, http.StatusConflict), "stale_revision")
	}
}
