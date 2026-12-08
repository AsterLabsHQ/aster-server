package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	domainworkitem "ones.local/backend/internal/domain/workitem"
	queryworkitem "ones.local/backend/internal/query/workitem"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld"
)

func TestWorkItemRevisionCoreHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	first := world.ticket("Visible revision target", "private first", "1", false)
	second := world.ticket("Visible revision peer", "", "2", false)
	projectPath := "/open/v1/projects/" + world.project.ID
	itemPath := projectPath + "/records/" + first.ID
	itemQuery := world.get(world.reader, itemPath)
	listQuery := world.query(http.MethodPost, world.reader, "nextCursor", func(cursor string) (string, any) {
		return projectPath + "/records:query", store.RecordQueryInput{FieldIDs: &[]string{}, Limit: 1, Cursor: cursor, Sort: "title_desc"}
	})
	crossSortedQuery := world.query(http.MethodPost, world.reader, "nextCursor", func(cursor string) (string, any) {
		return "/open/v1/records:query", queryworkitem.CrossProjectRecordQueryInput{
			Projects: []queryworkitem.CrossRecordProjectQuery{{ProjectID: world.project.ID, Query: queryworkitem.RecordQueryInput{FieldIDs: &[]string{}}}},
			Sort:     &queryworkitem.CrossProjectRecordSort{FieldKey: "priority-world", FieldKind: "number", Direction: "asc"},
			Limit:    1, Cursor: cursor,
		}
	})
	crossSortedBefore := captureAuthzWorld(t, "sorted work item query", crossSortedQuery, http.StatusOK, 2)
	detailBefore := captureAuthzWorld(t, "visible item", itemQuery, http.StatusOK, 1)
	listBefore := captureAuthzWorld(t, "sparse work item query", listQuery, http.StatusOK, 2)
	decode := func(raw []byte) domainworkitem.WorkItemSnapshot {
		t.Helper()
		var result domainworkitem.WorkItemSnapshot
		if err := json.Unmarshal(raw, &result); err != nil || !result.Revision.Valid() {
			t.Fatalf("invalid visible work item revision: %v, %s", err, raw)
		}
		return result
	}
	initial := decode(detailBefore[0].Body)
	var page queryworkitem.RecordQueryPage
	if err := json.Unmarshal(listBefore[0].Body, &page); err != nil || len(page.Items) != 1 ||
		page.Items[0].ID != first.ID || string(page.Items[0].WorkItemRevision) != string(initial.Revision) {
		t.Fatalf("sparse query and detail issued different revision scopes: %v, %s", err, listBefore[0].Body)
	}
	var sortedPage queryworkitem.CrossProjectRecordQueryPage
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

	crossSortedAfter := captureAuthzWorld(t, "after hidden patch sorted query", crossSortedQuery, http.StatusOK, 2)
	if err := testworld.Equal(crossSortedBefore, crossSortedAfter); err != nil {
		t.Fatal(err)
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
