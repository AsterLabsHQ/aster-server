package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

type recordRelatedViewHTTPTestStore struct {
	applicationHTTPTestStore
	workItemActor workitembiz.Actor
	view          string
	source        string
	query         workitembiz.RecordPageQuery
	ops           *workitembiz.RecordRelatedViewQuery
}

const resolvedRelatedViewTestName = "角色资产 · 交付清单"

func (s *recordRelatedViewHTTPTestStore) LocalRelatedViewCreateOptions(_ context.Context, actor workitembiz.Actor,
	project, record, view, source string) (workitembiz.RecordLinkViewCreateOptions, error) {
	s.workItemActor, s.project, s.record, s.view, s.source = actor, project, record, view, source
	link := workitemmodel.CreateRecordInitialLink{RelationID: "fixes", Direction: "reverse", RecordID: record,
		ViewID: view, SourceID: source, ExpectedFormID: "details", ExpectedAnchorRevision: testRelatedViewAnchorRevision}
	return workitembiz.RecordLinkViewCreateOptions{TypeID: "bug", Workflows: []workitemmodel.RecordFormWorkflow{{ID: "triage", Name: "缺陷分诊"}},
		ExpectedConfigRevision: 2, InitialLink: link}, nil
}

func TestLocalRelatedViewCreateOptionsRoute(t *testing.T) {
	data := &recordRelatedViewHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/related-views/overview/sources/local/create-options"
	request := httptest.NewRequest(http.MethodGet, path+"?workflowId=other", nil)
	request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || data.project != "" || !strings.Contains(response.Body.String(), "invalid_query") {
		t.Fatalf("unexpected options query reached storage: %d %s", response.Code, response.Body)
	}
	request = httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
	response = httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || data.workItemActor.InstallationID() != "installation" || data.project != "project" ||
		data.record != httpTestRecordID || data.view != "overview" || data.source != "local" ||
		!strings.Contains(response.Body.String(), `"workflows":[{"id":"triage"`) ||
		!strings.Contains(response.Body.String(), `"expectedConfigRevision":2,"initialLink":{"relationId":"fixes","direction":"reverse","recordId":"`+httpTestRecordID+`","viewId":"overview","sourceId":"local"`) {
		t.Fatalf("create options lost identity, workflow or initial link: %d %s", response.Code, response.Body)
	}
}

func (s *recordRelatedViewHTTPTestStore) ReadRecordRelatedView(_ context.Context, actor workitembiz.Actor, project, record, view string,
	input workitembiz.RecordPageQuery) (workitembiz.RecordRelatedViewPage, error) {
	s.workItemActor, s.project, s.record, s.view, s.query = actor, project, record, view, input
	columns := []workitemdata.RecordRelatedViewColumn{{ID: "title", Kind: "title", Name: "工作项名称"}}
	return workitembiz.RecordRelatedViewPage{Name: resolvedRelatedViewTestName, Items: []workitemdata.RecordRelatedViewItem{}, Columns: columns,
		FormID: "details", AnchorRevision: testRelatedViewAnchorRevision, ConfigRevision: 2}, nil
}

func (s *recordRelatedViewHTTPTestStore) QueryRecordRelatedView(_ context.Context, actor workitembiz.Actor, project, record, view string,
	input workitembiz.RecordRelatedViewQuery) (workitembiz.RecordRelatedViewPage, error) {
	s.workItemActor, s.project, s.record, s.view, s.ops = actor, project, record, view, &input
	return workitembiz.RecordRelatedViewPage{Name: resolvedRelatedViewTestName, Items: []workitemdata.RecordRelatedViewItem{}, Columns: []workitemdata.RecordRelatedViewColumn{},
		OperationColumns: []workitemdata.RecordRelatedViewColumn{{ID: "priority", Kind: "field", Name: "优先级", Position: 1, FieldKind: "number"}},
		FormID:           "details", AnchorRevision: testRelatedViewAnchorRevision, ConfigRevision: 2}, nil
}

func TestRecordRelatedViewReadRoute(t *testing.T) {
	data := &recordRelatedViewHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/related-views/overview"
	for _, test := range []struct {
		query, body string
		status      int
	}{
		{"?limit=3&cursor=opaque", `"formId":"details","anchorRevision":"` + testRelatedViewAnchorRevision + `","configRevision":2`, 200},
		{"?limit=101", "invalid_limit", 400},
		{"?limit=3&limit=4", "invalid_query", 400},
		{"?sourceId=outside", "invalid_query", 400},
	} {
		request := httptest.NewRequest(http.MethodGet, path+test.query, nil)
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.body) || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s got %d: %s", test.query, response.Code, response.Body)
		}
		if test.status == 200 && strings.Contains(response.Body.String(), `"operationColumns"`) {
			t.Fatalf("normal related view GET included optional query metadata: %s", response.Body)
		}
		if test.status == 200 && (!strings.Contains(response.Body.String(), `"name":"`+resolvedRelatedViewTestName+`"`) ||
			strings.Contains(response.Body.String(), `"nameTemplate"`)) {
			t.Fatalf("related view GET did not return only the resolved name: %s", response.Body)
		}
	}
	if data.workItemActor.InstallationID() != "installation" || data.project != "project" || data.record != httpTestRecordID ||
		data.view != "overview" || data.query != (workitembiz.RecordPageQuery{Limit: 3, Cursor: "opaque"}) {
		t.Fatalf("detail related view lost scoped inputs: %+v", data)
	}
}

func TestRecordRelatedViewQueryRoute(t *testing.T) {
	data := &recordRelatedViewHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/related-views/overview:query"
	for _, test := range []struct {
		query, body, want string
		status            int
	}{
		{"?limit=2", `{}`, "invalid_query", 400},
		{"", `{"limit":0}`, "invalid_json", 400},
		{"", `{"cursor":1}`, "invalid_json", 400},
		{"", `{"sortDirection":"desc"}`, "invalid_json", 400},
		{"", `{"sortColumnId":"priority","sortDirection":"other"}`, "invalid_json", 400},
		{"", `{"groupColumnId":"*"}`, "invalid_json", 400},
		{"", `{"groupColumnId":"priority","groupColumnId":"status"}`, "invalid_json", 400},
		{"", `{"groupColumnId":null}`, "invalid_json", 400},
		{"", `{"skipViewDefaults":null}`, "invalid_json", 400},
		{"", `{"skipViewDefaults":"true"}`, "invalid_json", 400},
		{"", `{"skipViewDefaults":true,"skipViewDefaults":false}`, "invalid_json", 400},
		{"", `{"filter":{"any":[]}}`, "invalid_json", 400},
		{"", `{"filter":{"fieldKey":"priority","operator":"eq","value":5}}`, "invalid_json", 400},
		{"", `{"sourceId":"outside"}`, "invalid_json", 400},
		{"", `{"limit":3,"cursor":"query-page","sortColumnId":"priority","sortDirection":"desc","groupColumnId":"status","skipViewDefaults":true,` +
			`"filter":{"all":[{"fieldId":"priority","operator":"gt","value":9007199254740993}]}}`, `"operationColumns":[{"id":"priority"`, 200},
	} {
		request := httptest.NewRequest(http.MethodPost, path+test.query, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.want) || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s %s got %d: %s", test.query, test.body, response.Code, response.Body)
		}
		if test.status != 200 && data.ops != nil {
			t.Fatalf("invalid query reached the store: %+v", data.ops)
		}
		if test.status == 200 && (!strings.Contains(response.Body.String(), `"name":"`+resolvedRelatedViewTestName+`"`) ||
			strings.Contains(response.Body.String(), `"nameTemplate"`)) {
			t.Fatalf("queried related view did not return only the resolved name: %s", response.Body)
		}
	}
	if data.workItemActor.InstallationID() != "installation" || data.project != "project" || data.record != httpTestRecordID || data.view != "overview" ||
		data.ops == nil || data.ops.Limit != 3 || data.ops.Cursor != "query-page" || data.ops.SortColumnID != "priority" ||
		data.ops.SortDirection != "desc" || data.ops.GroupColumnID != "status" || !data.ops.SkipViewDefaults || data.ops.Filter == nil || len(data.ops.Filter.All) != 1 ||
		string(data.ops.Filter.All[0].Value) != "9007199254740993" {
		t.Fatalf("related view query lost authenticated or exact numeric arguments: %+v", data)
	}
}
