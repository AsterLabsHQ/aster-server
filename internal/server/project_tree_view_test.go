package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

type projectTreeHTTPTestStore struct {
	applicationHTTPTestStore
	caller viewsquery.Caller
	view   string
	query  viewsquery.TreeQuery
}

func (s *projectTreeHTTPTestStore) Views(context.Context, authz.Subject, string) ([]viewsquery.ProjectViewSettings, error) {
	return nil, nil
}

func (s *projectTreeHTTPTestStore) View(context.Context, authz.Subject, string, string) (viewsquery.ProjectViewSettings, error) {
	return viewsquery.ProjectViewSettings{}, nil
}

func (s *projectTreeHTTPTestStore) QueryProjectViewTree(_ context.Context, caller viewsquery.Caller, project, view string,
	input viewsquery.TreeQuery,
) (viewsquery.TreePage, error) {
	s.caller, s.project, s.view, s.query = caller, project, view, input
	return viewsquery.TreePage{Rows: []viewsquery.TreeRow{{
		ProjectID: project, Level: 2, ParentID: input.ParentID, ChildCount: 1,
		Record: viewsquery.WorkItemQuerySnapshot{
			ID:          httpTestPeerRecordID,
			Values:      map[string]json.RawMessage{},
			AssigneeIDs: []string{},
			Revision:    viewsquery.WorkItemRevision(testRelatedViewAnchorRevision),
		},
	}}}, nil
}

func TestProjectTreeViewRoute(t *testing.T) {
	const path = "/open/v1/projects/project/views/portfolio/records:query-tree"
	data := &projectTreeHTTPTestStore{}
	server := testServer(t, data)
	for _, test := range []struct {
		query string
		body  string
		code  int
	}{
		{"?limit=2", `{}`, http.StatusBadRequest},
		{"", `{"parentId":"` + httpTestRecordID + `"}`, http.StatusBadRequest},
		{"", `{"parentLevel":1}`, http.StatusBadRequest},
		{"", `{"parentId":"malformed","parentLevel":1}`, http.StatusBadRequest},
		{"", `{"parentId":"` + httpTestRecordID + `","parentLevel":0}`, http.StatusBadRequest},
		{"", `{"parentId":"` + httpTestRecordID + `","parentLevel":10}`, http.StatusBadRequest},
		{"", `{"cursor":null}`, http.StatusBadRequest},
		{"", `{"search":null}`, http.StatusBadRequest},
		{"", `{"search":"a","Search":"b"}`, http.StatusBadRequest},
		{"", `{"expandDepth":11}`, http.StatusBadRequest},
		{"", `{"filter":{}}`, http.StatusBadRequest},
		{"", `{"offset":null}`, http.StatusBadRequest},
		{"", `{"offset":"4"}`, http.StatusBadRequest},
		{"", `{"offset":0,"toggledIds":"` + httpTestRecordID + `"}`, http.StatusBadRequest},
		{"", `{"parentId":"` + httpTestRecordID + `","parentLevel":1,"cursor":"opaque","limit":2,"expandDepth":3,"search":"需求"}`, http.StatusOK},
	} {
		request := httptest.NewRequest(http.MethodPost, path+test.query, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.code {
			t.Fatalf("%s got %d: %s", test.body, response.Code, response.Body)
		}
		if test.code != http.StatusOK && data.view != "" {
			t.Fatalf("invalid input reached storage: %s", test.body)
		}
		if test.code == http.StatusOK && (!strings.Contains(response.Body.String(), `"revision":"`+testRelatedViewAnchorRevision+`"`) ||
			strings.Contains(response.Body.String(), `"revision":791`) || strings.Contains(response.Body.String(), httpTestMissingRecordID) ||
			strings.Contains(response.Body.String(), `"childCount":900`)) {
			t.Fatalf("tree response exposed unprojected work item data: %s", response.Body)
		}
	}
	wantDigest := sha256.Sum256([]byte(oauthTestAccessToken))
	if data.caller.Subject.InstallationID() != "installation" || data.caller.InstallationTokenDigest != wantDigest ||
		data.project != "project" || data.view != "portfolio" ||
		!reflect.DeepEqual(data.query, viewsquery.TreeQuery{ParentID: httpTestRecordID, ParentLevel: 1, Cursor: "opaque", Limit: 2, ExpandDepth: 3, Search: "需求"}) {
		t.Fatalf("tree request lost authority or paging coordinates: %+v", data)
	}
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"offset":40,"positionOf":"`+httpTestRecordID+`","toggledIds":["`+httpTestPeerRecordID+`"],"expandDepth":2}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	offset := 40
	if response.Code != http.StatusOK || !reflect.DeepEqual(data.query, viewsquery.TreeQuery{Offset: &offset, PositionOf: httpTestRecordID, ToggledIDs: []string{httpTestPeerRecordID}, ExpandDepth: 2}) {
		t.Fatalf("a window request got %d and reached storage as %+v", response.Code, data.query)
	}
}

func TestTreeViewSettingsRejectMalformedNestedCriteria(t *testing.T) {
	for _, raw := range []string{
		`{"treeId":"delivery"}`,
		`{"treeId":"delivery","depth":2,"levels":[{"level":2,"filter":{"all":[{"fieldId":"state","FieldId":"secret","operator":"is_set"}]}}]}`,
		`{"treeId":"delivery","depth":2,"levels":[{"level":2,"filter":null}]}`,
		`{"treeId":"delivery","depth":2,"levels":[{"level":2,"sort":"title_asc","formulaSort":{"fieldId":"score","direction":"asc"}}]}`,
		`{"treeId":"delivery","depth":2,"levels":[{"level":2,"columns":[null]}]}`,
	} {
		if err := validateProjectTreeViewSettingsJSON([]byte(raw)); err == nil {
			t.Errorf("accepted malformed tree settings %s", raw)
		}
	}
	const settings = `{"treeId":"delivery","depth":2,"levels":[{"level":2,"filter":{"fieldId":"state","operator":"is_set"},"columns":["state"]}]}`
	if err := validateProjectTreeViewSettingsJSON([]byte(settings)); err != nil {
		t.Fatalf("valid depth settings failed: %v", err)
	}
}
