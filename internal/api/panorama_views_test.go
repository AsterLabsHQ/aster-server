package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestPanoramaViewHTTPValidation(t *testing.T) {
	server := testServer(t, &testStore{}, true)
	const views = "/open/v1/panorama-views"
	const query = views + "/panorama/records:query"
	cases := []struct {
		method, path, body, code string
	}{
		{http.MethodPost, views, `{"sources":[null]}`, "invalid_json"},
		{http.MethodPost, views, `{"sources":[{"projectId":"p","typeId":"t","filter":{"all":[{"fieldId":"a","fieldId":"b","operator":"is_set"}]}}]}`, "invalid_json"},
		{http.MethodPost, views, `{"sources":[{"projectId":"p","typeId":"t","filter":{"all":[]}}]}`, "invalid_json"},
		{http.MethodPost, views, `{"columns":[{"id":"c","name":"Title","mappings":[{"projectId":"p","typeId":"t","fieldID":"a"}]}]}`, "invalid_json"},
		{http.MethodPost, views, `{"columns":[{"id":"c","name":"Title","operationsKind":"text","mappings":[{"projectId":"p","typeId":"t","fieldId":"a"}]}]}`, "invalid_json"},
		{http.MethodPost, views, `{"defaultOperations":null}`, "invalid_json"},
		{http.MethodPost, views, `{"defaultOperations":{"skipViewDefaults":false}}`, "invalid_json"},
		{http.MethodPost, views, `{"defaultOperations":{"filter":{"all":[{"fieldId":"a","operator":"eq","value":1,"value":2}]}}}`, "invalid_json"},
		{http.MethodPost, views, `{"defaultOperations":{"groupColumnId":"invalid id"}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":null}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"scope":"fixed"}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"dateRange":{}}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"search":"release"}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"memberIds":["member-a"]}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"scope":"team","teamIds":[]}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"scope":"team","memberIds":["member-a","member-a"]}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"includeNodeTasks":false,"includeNodeTasks":true}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"onlyScheduledMembers":null}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["review"],"label":"Extra"}]}}`, "invalid_json"},
		{http.MethodPost, views, `{"workloadTimelineDefaults":{"memberSort":"name_asc"}}`, "invalid_json"},
		{http.MethodPut, views + "/panorama", `{"revision":2,"workloadTimelineDefaults":{"includeUnscheduled":"false"}}`, "invalid_json"},
		{http.MethodPost, query, `{"limit":0}`, "invalid_json"},
		{http.MethodPost, query, `{"search":"alpha","unknown":"value"}`, "invalid_json"},
		{http.MethodPost, query, `{"sortColumnId":null}`, "invalid_json"},
		{http.MethodPost, query, `{"sortDirection":"sideways"}`, "invalid_json"},
		{http.MethodPost, query, `{"skipViewDefaults":null}`, "invalid_json"},
		{http.MethodPost, query, `{"skipViewDefaults":"true"}`, "invalid_json"},
		{http.MethodPost, query, `{"groupColumnId":"col","groupColumnId":"another"}`, "invalid_json"},
		{http.MethodPost, query, `{"filter":{"any":[{"fieldId":"col","fieldId":"second","operator":"is_set"}]}}`, "invalid_json"},
		{http.MethodPut, views + "/panorama", `{"name":"Team"}`, "invalid_revision"},
		{http.MethodDelete, views + "/panorama?revision=1&revision=2", "", "invalid_revision"},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s %s returned %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
}

type panoramaQueryTestStore struct {
	testStore
	store.PanoramaViewQueryInput
	viewInput store.PanoramaViewInput
}

func (s *panoramaQueryTestStore) QueryPanoramaView(_ context.Context, _ store.Principal, _ string, input store.PanoramaViewQueryInput) (store.PanoramaViewPage, error) {
	s.PanoramaViewQueryInput = input
	return store.PanoramaViewPage{Items: []store.PanoramaViewItem{}, ViewRevision: 1}, nil
}

func (s *panoramaQueryTestStore) UpdatePanoramaView(_ context.Context, _ store.Principal, id string, input store.PanoramaViewInput) (store.PanoramaView, error) {
	s.viewInput = input
	return store.PanoramaView{ID: id, PanoramaViewInput: input}, nil
}

func (s *panoramaQueryTestStore) CreatePanoramaView(_ context.Context, _ store.Principal, input store.PanoramaViewInput) (store.PanoramaView, error) {
	s.viewInput = input
	return store.PanoramaView{ID: "panorama", PanoramaViewInput: input}, nil
}

func TestPanoramaQueryPassesExactOperandsToStore(t *testing.T) {
	data := &panoramaQueryTestStore{}
	server := testServer(t, data, true)
	request := httptest.NewRequest(http.MethodPost, "/open/v1/panorama-views/panorama/records:query", strings.NewReader(
		`{"filter":{"all":[{"fieldId":"estimate","operator":"gte","value":9007199254740993.01}]},"groupColumnId":"delivery","sortColumnId":"estimate","sortDirection":"desc","skipViewDefaults":true}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("request returned %d: %s", response.Code, response.Body)
	}
	input := data.PanoramaViewQueryInput
	if input.GroupColumnID != "delivery" || input.SortColumnID != "estimate" || input.SortDirection != "desc" || !input.SkipViewDefaults ||
		input.Filter == nil || len(input.Filter.All) != 1 || string(input.Filter.All[0].Value) != "9007199254740993.01" {
		t.Fatalf("query options were not passed through: %+v", input)
	}
}

func TestPanoramaViewDefaultOperationsInput(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		check      func(store.PanoramaViewInput) bool
	}{
		{"omit", `{"revision":2}`, func(input store.PanoramaViewInput) bool { return input.DefaultOperations == nil }},
		{"clear", `{"revision":2,"defaultOperations":{}}`, func(input store.PanoramaViewInput) bool {
			return input.DefaultOperations != nil && input.DefaultOperations.Filter == nil && input.DefaultOperations.GroupColumnID == ""
		}},
		{"change", `{"revision":2,"defaultOperations":{"filter":{"fieldId":"estimate","operator":"gt","value":9007199254740993.01},"groupColumnId":"stage"}}`, func(input store.PanoramaViewInput) bool {
			defaults := input.DefaultOperations
			return defaults != nil && defaults.GroupColumnID == "stage" && defaults.Filter != nil && string(defaults.Filter.Value) == "9007199254740993.01"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &panoramaQueryTestStore{}
			server := testServer(t, data, true)
			request := httptest.NewRequest(http.MethodPut, "/open/v1/panorama-views/panorama", strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != http.StatusOK || !tc.check(data.viewInput) {
				t.Errorf("request returned %d: %s, captured %+v", response.Code, response.Body, data.viewInput)
			}
		})
	}
}

func TestPanoramaViewWorkloadTimelineDefaultsInput(t *testing.T) {
	const views = "/open/v1/panorama-views"
	const defaults = `{"scope":"team","teamIds":["` + testPlanningTeamID + `"],"memberIds":["member-a"],"includeDirectSubtasks":true,"includeUnscheduled":true,"includeNodeTasks":true,"onlyScheduledMembers":true,"memberSort":"allocated_minutes_asc","nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["verify"]}]}`
	for _, tc := range []struct {
		name, method, path, body string
		status                   int
		check                    func(store.PanoramaViewInput) bool
	}{
		{"create", http.MethodPost, views, `{"workloadTimelineDefaults":` + defaults + `}`, http.StatusCreated, func(input store.PanoramaViewInput) bool {
			options := input.WorkloadTimelineDefaults
			return options != nil && options.Scope == "team" && len(options.TeamIDs) == 1 && options.TeamIDs[0] == testPlanningTeamID &&
				len(options.MemberIDs) == 1 && options.MemberIDs[0] == "member-a" && options.IncludeDirectSubtasks && options.IncludeUnscheduled &&
				options.IncludeNodeTasks && options.OnlyScheduledMembers && options.MemberSort == "allocated_minutes_asc" &&
				len(options.NodeFilters) == 1 && options.NodeFilters[0].ProjectID == "p" && options.NodeFilters[0].TypeID == "t" &&
				len(options.NodeFilters[0].NodeIDs) == 1 && options.NodeFilters[0].NodeIDs[0] == "verify"
		}},
		{"omit", http.MethodPut, views + "/panorama", `{"revision":2}`, http.StatusOK, func(input store.PanoramaViewInput) bool {
			return input.WorkloadTimelineDefaults == nil
		}},
		{"clear", http.MethodPut, views + "/panorama", `{"revision":2,"workloadTimelineDefaults":{}}`, http.StatusOK, func(input store.PanoramaViewInput) bool {
			return input.WorkloadTimelineDefaults != nil && input.WorkloadTimelineDefaults.Scope == "" && !input.WorkloadTimelineDefaults.OnlyScheduledMembers
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &panoramaQueryTestStore{}
			server := testServer(t, data, false)
			response := sendPanoramaMetricRequest(t, server, tc.method, tc.path, tc.body, testToken, tc.status)
			if !tc.check(data.viewInput) {
				t.Fatalf("request returned %d: %s, captured %+v", response.Code, response.Body, data.viewInput)
			}
		})
	}
}
