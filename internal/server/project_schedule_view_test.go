package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

type projectScheduleHTTPTestStore struct {
	applicationHTTPTestStore
	caller viewsquery.Caller
	view   string
	query  schedulequery.Query
}

func (s *projectScheduleHTTPTestStore) QueryProjectViewSchedule(_ context.Context, caller viewsquery.Caller, project, view string,
	input schedulequery.Query,
) (schedulequery.Page, error) {
	s.caller, s.project, s.view, s.query = caller, project, view, input
	rev := viewsquery.WorkItemRevision(testRelatedViewAnchorRevision)
	return schedulequery.Page{
		TreePage: viewsquery.TreePage{Rows: []viewsquery.TreeRow{{
			ProjectID: project, Level: 2, ParentID: input.ParentID, ChildCount: 1,
			Record: viewsquery.WorkItemQuerySnapshot{ID: httpTestPeerRecordID, Revision: rev},
		}}},
		Bars: []schedulequery.Bar{{Kind: "work_item", ProjectID: project, RecordID: httpTestPeerRecordID,
			Title: "Item", Scheduled: true, StartDate: input.StartDate, WorkItemRevision: rev}},
		PeerBars: []schedulequery.Bar{}, Dependencies: []schedulequery.Dependency{}, CriticalPaths: []schedulequery.CriticalPath{},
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
		{"", `{"startDate":"2026-01-01","endDate":"2036-01-09"}`, "invalid_schedule_window"},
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
	expected := schedulequery.Query{StartDate: "2026-01-01", EndDate: "2027-01-01", TreeQuery: viewsquery.TreeQuery{
		ParentID: httpTestRecordID, ParentLevel: 1, Limit: 2, Cursor: "opaque", ExpandDepth: 3, Search: "范围",
	}}
	if data.caller.Subject.InstallationID() != "installation" || data.project != "project" || data.view != "portfolio" || !reflect.DeepEqual(data.query, expected) {
		t.Fatalf("schedule lost caller, date window, or tree coordinate: %+v", data)
	}
}

func TestScheduleZoomInProjectAndTemplateSettings(t *testing.T) {
	for _, template := range []bool{false, true} {
		for _, zoom := range []string{"two_months", "half_year"} {
			if err := validateProjectViewScheduleSettingsJSON([]byte(`{"zoom":"`+zoom+`"}`), template); err != nil {
				t.Errorf("template=%t zoom=%s: %v", template, zoom, err)
			}
		}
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
		`{"layout":"month"}`,
		`{"layout":null}`,
		`{"calendar":null}`,
		`{"zoom":"hour"}`,
		`{"zoom":null}`,
		`{"colorBy":null}`,
		`{"colorBy":{"property":"priority"}}`,
		`{"calendar":{"endFieldId":"due"}}`,
		`{"calendar":{"startFieldId":"due","endFieldId":null}}`,
		`{"calendar":{"startFieldId":"due","fieldId":"due"}}`,
	} {
		if err := validateProjectViewScheduleSettingsJSON([]byte(raw), false); err == nil {
			t.Errorf("accepted malformed schedule settings %s", raw)
		}
	}
	const settings = `{"columns":[],"levels":[{"level":2,"columns":["severity"]}],"nodeFilter":{"assigneeIds":["reviewer"],"scheduled":false,"scheduleRequired":true,"statuses":["active"]},"showTasks":true,"layout":"gantt","calendar":{"startFieldId":"began","endFieldId":"due"},"zoom":"week","colorBy":{"property":"status"}}`
	if err := validateProjectViewScheduleSettingsJSON([]byte(settings), false); err != nil {
		t.Fatalf("valid project settings failed: %v", err)
	}
	if err := validateProjectViewScheduleSettingsJSON([]byte(settings), true); err == nil {
		t.Fatal("template accepted a concrete project member filter")
	}
}
