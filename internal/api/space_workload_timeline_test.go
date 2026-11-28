package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type spaceWorkloadTimelineHTTPStore struct {
	testStore
	actor   store.Principal
	spaceID string
	input   *store.PanoramaWorkloadTimelineInput
	page    store.PanoramaWorkloadTimelinePage
	err     error
}

func (s *spaceWorkloadTimelineHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (store.Principal, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *spaceWorkloadTimelineHTTPStore) QuerySpaceWorkloadTimeline(_ context.Context, actor store.Principal, spaceID string,
	input store.PanoramaWorkloadTimelineInput,
) (store.PanoramaWorkloadTimelinePage, error) {
	s.actor, s.spaceID, s.input = actor, spaceID, &input
	return s.page, s.err
}

func TestSpaceWorkloadTimelineTransport(t *testing.T) {
	const path = "/open/v1/spaces/production/workload-timeline:query"
	const dates = `"dateRange":{"startDate":"2026-11-30","endDate":"2026-11-30"}`
	const scope = `"scope":"team",`
	const roster = `"teamIds":["` + testPlanningTeamID + `"],"memberIds":["member-a"],`
	const valid = `{` + scope + roster + dates + `,"useViewDefaults":false,"includeDirectSubtasks":false,"includeNodeTasks":true,"includeUnscheduled":true,"onlyScheduledMembers":true,"memberSort":"allocated_minutes_desc","nodeFilters":[{"projectId":"project","typeId":"t","nodeIds":["review"]}],"search":"Release","limit":45,"cursor":"continue"}`
	data := &spaceWorkloadTimelineHTTPStore{page: store.PanoramaWorkloadTimelinePage{
		CalendarRevision: 2,
		DateRange:        store.PanoramaMetricDateRange{StartDate: "2026-11-30", EndDate: "2026-11-30"},
		Days:             []store.WorkCalendarDay{{Date: "2026-11-30", Working: true}},
		Members:          []store.PanoramaWorkloadTimelineMember{},
		Items:            []store.PanoramaWorkloadTimelineItem{},
		NextCursor:       "next-page",
	}}
	server := testServer(t, data, false)
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, valid, "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, valid, oauthTestAccessToken, http.StatusForbidden)
	for _, invalid := range []string{
		`{` + scope + roster + `"dateRange":{"startDate":"2026-11-30"}}`,
		strings.Replace(valid, `"useViewDefaults":false`, `"useViewDefaults":null`, 1),
		strings.Replace(valid, `"memberIds":["member-a"]`, `"memberIds":[null]`, 1),
		strings.Replace(valid, `"includeDirectSubtasks":false`, `"includeDirectSubtasks":"false"`, 1),
		strings.Replace(valid, `"nodeIds":["review"]`, `"nodeIds":["review","review"]`, 1),
		strings.Replace(valid, `"search":"Release"`, `"unknown":"Release"`, 1),
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, invalid, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid shape returned the wrong error: %s", response.Body)
		}
	}
	if data.input != nil {
		t.Fatal("invalid or unauthenticated queries reached space timeline storage")
	}
	for _, wrongScope := range []string{
		`{` + roster + dates + `}`, `{"scope":"personal",` + roster + dates + `}`, `{` + scope + dates + `}`,
		strings.Replace(valid, `"useViewDefaults":false`, `"useViewDefaults":true`, 1),
		strings.Replace(valid, `"includeDirectSubtasks":false`, `"includeDirectSubtasks":true`, 1),
	} {
		data.input = nil
		data.err = &store.Error{Status: http.StatusBadRequest, Code: "invalid_panorama_workload_timeline"}
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, wrongScope, testToken, http.StatusBadRequest)
		if data.input == nil || !strings.Contains(response.Body.String(), `"code":"invalid_panorama_workload_timeline"`) {
			t.Fatalf("invalid space scope or incompatible options lost the domain error: %s", response.Body)
		}
	}
	for _, issue := range []store.Error{
		{Status: http.StatusBadRequest, Code: "panorama_workload_source_limit"},
		{Status: http.StatusBadRequest, Code: "invalid_panorama_workload_node_filters"},
		{Status: http.StatusNotFound, Code: "planning_team_unavailable"},
		{Status: http.StatusConflict, Code: "stale_query_cursor"},
	} {
		data.err = &issue
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, valid, testToken, issue.Status)
		if !strings.Contains(response.Body.String(), `"code":"`+issue.Code+`"`) {
			t.Fatalf("space timeline hid a store error: %s", response.Body)
		}
	}
	data.err = nil
	response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, valid, testToken, http.StatusOK)
	input := data.input
	if input == nil || input.Scope != "team" || input.UseViewDefaults || input.IncludeDirectSubtasks ||
		!input.IncludeNodeTasks || !input.IncludeUnscheduled || !input.OnlyScheduledMembers || data.spaceID != "production" ||
		data.actor.MemberID != "member" || input.Search != "Release" || input.Limit != 45 || input.Cursor != "continue" ||
		!slices.Equal(input.TeamIDs, []string{testPlanningTeamID}) || !slices.Equal(input.MemberIDs, []string{"member-a"}) ||
		input.MemberSort != "allocated_minutes_desc" || len(input.NodeFilters) != 1 ||
		!slices.Equal(input.NodeFilters[0].NodeIDs, []string{"review"}) {
		t.Fatalf("valid space timeline lost roster, filters or options: %+v", input)
	}
	var page store.PanoramaWorkloadTimelinePage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || page.ViewRevision != 0 || page.CalendarRevision != 2 ||
		len(page.Days) != 1 || page.NextCursor != "next-page" || !strings.Contains(response.Body.String(), `"viewRevision":0`) {
		t.Fatalf("ad hoc query lost the shared timeline shape or zero view revision: %v %s", err, response.Body)
	}
}
