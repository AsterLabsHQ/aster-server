package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type projectScheduleHTTPTestStore struct {
	applicationHTTPTestStore
	view  string
	query store.RecordScheduleQuery
}

func (s *projectScheduleHTTPTestStore) QueryProjectViewSchedule(_ context.Context, actor store.Principal, project, view string,
	input store.RecordScheduleQuery,
) (store.RecordSchedulePage, error) {
	s.actor, s.project, s.view, s.query = actor, project, view, input
	count := int64(900)
	return store.RecordSchedulePage{
		RecordTreePage: store.RecordTreePage{Rows: []store.RecordTreeRow{{
			ProjectID: project, Level: 2, ParentID: input.ParentID, ChildCount: 1,
			Record: store.RecordQueryItem{ID: httpTestPeerRecordID, Revision: 791, WorkItemRevision: testRelatedViewAnchorRevision,
				Parent: &store.RecordHierarchyParent{ID: httpTestMissingRecordID}, ChildCount: &count},
		}}},
		Bars: []store.RecordScheduleBar{{Kind: "work_item", ProjectID: project, RecordID: httpTestPeerRecordID,
			Title: "Item", Scheduled: true, StartDate: input.StartDate, WorkItemRevision: testRelatedViewAnchorRevision}},
		PeerBars: []store.RecordScheduleBar{}, Dependencies: []store.RecordScheduleDependency{}, CriticalPaths: []store.RecordScheduleCriticalPath{},
	}, nil
}

func TestProjectScheduleViewRoute(t *testing.T) {
	const path = "/open/v1/projects/project/views/portfolio/records:query-schedule"
	const validDates = `"startDate":"2026-01-01","endDate":"2027-01-01"`
	data := &projectScheduleHTTPTestStore{}
	server := testServer(t, data)
	for _, test := range []struct {
		query, body, errorCode string
	}{
		{"?limit=2", `{` + validDates + `}`, "invalid_query"},
		{"", `{"startDate":"2026-01-01"}`, "invalid_schedule_window"},
		{"", `{"startDate":"2026-1-01","endDate":"2026-02-01"}`, "invalid_schedule_window"},
		{"", `{"startDate":"2026-02-01","endDate":"2026-01-01"}`, "invalid_schedule_window"},
		{"", `{"startDate":"2026-01-01","endDate":"2027-01-02"}`, "invalid_schedule_window"},
		{"", `{"startDate":null,"endDate":"2026-01-01"}`, "invalid_json"},
		{"", `{"startDate":123,"endDate":"2026-01-01"}`, "invalid_json"},
		{"", `{"startDate":"2026-01-01","startDate":"2026-01-02","endDate":"2026-01-12"}`, "invalid_json"},
		{"", `{` + validDates + `,"parentLevel":1}`, "invalid_json"},
		{"", `{` + validDates + `,"filter":{}}`, "invalid_json"},
		{"", `{` + validDates + `,"parentId":"` + httpTestRecordID + `","parentLevel":1,"limit":2,"cursor":"opaque","expandDepth":3,"search":"范围"}`, ""},
	} {
		request := httptest.NewRequest(http.MethodPost, path+test.query, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		body := response.Body.String()
		if test.errorCode != "" {
			if response.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"`+test.errorCode+`"`) || data.view != "" {
				t.Fatalf("invalid schedule input %s reached storage or returned %d: %s", test.body, response.Code, body)
			}
			continue
		}
		if response.Code != http.StatusOK || strings.Count(body, `"revision":"`+testRelatedViewAnchorRevision+`"`) != 2 ||
			strings.Contains(body, `"revision":791`) || strings.Contains(body, httpTestMissingRecordID) || strings.Contains(body, `"childCount":900`) ||
			!strings.Contains(body, `"peerBars":[]`) || !strings.Contains(body, `"dependencies":[]`) || !strings.Contains(body, `"criticalPaths":[]`) {
			t.Fatalf("unexpected schedule response %d: %s", response.Code, body)
		}
	}
	expected := store.RecordScheduleQuery{StartDate: "2026-01-01", EndDate: "2027-01-01", RecordTreeQuery: store.RecordTreeQuery{
		ParentID: httpTestRecordID, ParentLevel: 1, Limit: 2, Cursor: "opaque", ExpandDepth: 3, Search: "范围",
	}}
	if data.actor.InstallationID != "installation" || data.project != "project" || data.view != "portfolio" || data.query != expected {
		t.Fatalf("schedule lost caller, date window, or tree coordinate: %+v", data)
	}
}

func TestScheduleViewSettingsRejectMalformedNestedProperties(t *testing.T) {
	for _, raw := range []string{
		`{"columns":null}`,
		`{"levels":null}`,
		`{"levels":[null]}`,
		`{"levels":[{"level":2}]}`,
		`{"levels":[{"level":2,"columns":null}]}`,
		`{"nodeFilter":{"statuses":null}}`,
		`{"nodeFilter":{"statuses":["completed",null]}}`,
		`{"nodeFilter":{"assigneeIds":null}}`,
		`{"nodeFilter":{"scheduled":"false"}}`,
		`{"nodeFilter":{"scheduled":false,"Scheduled":true}}`,
		`{"showDependencies":0}`,
	} {
		if err := validateProjectViewScheduleSettingsJSON([]byte(raw), false); err == nil {
			t.Errorf("accepted malformed schedule settings %s", raw)
		}
	}
	const settings = `{"columns":[],"levels":[{"level":2,"columns":["severity"]}],"nodeFilter":{"assigneeIds":["reviewer"],"scheduled":false,"scheduleRequired":true,"statuses":["active"]},"showTasks":true}`
	if err := validateProjectViewScheduleSettingsJSON([]byte(settings), false); err != nil {
		t.Fatalf("valid project settings failed: %v", err)
	}
	if err := validateProjectViewScheduleSettingsJSON([]byte(settings), true); err == nil {
		t.Fatal("template accepted a concrete project member filter")
	}
}
