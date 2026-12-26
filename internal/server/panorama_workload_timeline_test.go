package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

type panoramaWorkloadTimelineHTTPStore struct {
	testStore
	panoramaquery.Reader
	subject authz.Subject
	view    string
	input   *panoramaquery.WorkloadTimelineInput
	page    panoramaquery.PanoramaWorkloadTimelinePage
	err     error
}

func (s *panoramaWorkloadTimelineHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaWorkloadTimelineHTTPStore) QueryPanoramaWorkloadTimeline(_ context.Context, subject authz.Subject, view string,
	input panoramaquery.WorkloadTimelineInput,
) (panoramaquery.PanoramaWorkloadTimelinePage, error) {
	s.subject, s.view, s.input = subject, view, &input
	return s.page, s.err
}

func TestPanoramaWorkloadTimelineTransport(t *testing.T) {
	const readRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const taskRevision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const monday, tuesday, wednesday = "2026-11-30", "2026-12-01", "2026-12-02"
	estimate, memberEstimate, allocated, taskAllocation := 60, 30, "40", "20"
	data := &panoramaWorkloadTimelineHTTPStore{page: panoramaquery.PanoramaWorkloadTimelinePage{
		ViewRevision: readRevision, WorkloadTimelinePage: panoramaquery.WorkloadTimelinePage{CalendarRevision: 3, NextCursor: "continue",
			DateRange: panoramaquery.MetricDateRange{StartDate: monday, EndDate: wednesday},
			Days:      []panoramaquery.WorkloadTimelineDay{{Date: monday, Working: true, AvailableMinutes: 480}, {Date: tuesday}, {Date: wednesday, Working: true, AvailableMinutes: 480}},
			Members:   []panoramaquery.WorkloadTimelineMember{{MemberID: "member-a", Name: "Alex", ScheduledCount: 2, ScheduledWorkItemCount: 1, IncompleteCount: 1, AllocatedMinutes: &allocated, DailyMinutes: []int{20, 0, 20}}},
			Items: []panoramaquery.WorkloadTimelineItem{{
				MemberID: "member-a", ProjectID: "project", ProjectName: "Release project", RecordID: "child", ParentRecordID: "parent",
				RecordTitle: "Release task", RecordTypeID: "task", RecordTypeName: "Task", Kind: "subtask", Name: "Release task",
				Status: "todo", StatusName: "To do", StatusCategory: "todo", ScheduleStatus: "scheduled",
				PlannedStartDate: monday, PlannedDueDate: "2026-12-03", EstimatedMinutes: &estimate, AllocatedMinutes: &allocated,
				Segments: []panoramaquery.WorkloadTimelineSegment{{StartDate: monday, DueDate: "2026-12-03", DisplayStartDate: monday, DisplayDueDate: wednesday, EstimatedMinutes: &estimate}},
			}},
		}}}
	server := testServer(t, data)
	const path = testPanoramaMetricView + "/workload-timeline:query"
	const dates = `"dateRange":{"startDate":"2026-11-30","endDate":"2026-12-02"}`
	const personal = `{` + dates + `}`
	const team = `{"scope":"team",` + dates + `,"teamIds":["` + testPlanningTeamID +
		`"],"memberIds":["member-a","member-b"],"search":"Release","includeDirectSubtasks":true,"includeNodeTasks":true,"includeUnscheduled":true,"limit":200,"cursor":"next"}`
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, personal, "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, personal, oauthTestAccessToken, http.StatusForbidden)
	for _, invalid := range []string{
		`{}`,
		`{"dateRange":null}`,
		`{"dateRange":{"startDate":"2026-11-30"}}`,
		`{"dateRange":{"startDate":"2026-11-30","endDate":4}}`,
		strings.Replace(team, `"team"`, `"both"`, 1),
		strings.Replace(team, `["`+testPlanningTeamID+`"]`, `[]`, 1),
		strings.Replace(team, testPlanningTeamID, strings.ToUpper(testPlanningTeamID), 1),
		strings.Replace(team, `"member-b"`, `"member-a"`, 1),
		strings.Replace(team, `"member-b"`, `null`, 1),
		strings.Replace(team, `"includeUnscheduled":true`, `"includeUnscheduled":"true"`, 1),
		strings.Replace(team, `"includeUnscheduled":true`, `"includeUnscheduled":true,"includeUnscheduled":false`, 1),
		strings.Replace(team, `"includeNodeTasks":true`, `"includeNodeTasks":"true"`, 1),
		strings.Replace(team, `"includeNodeTasks":true`, `"includeNodeTasks":null`, 1),
		strings.Replace(team, `"includeNodeTasks":true`, `"includeNodeTasks":true,"includeNodeTasks":false`, 1),
		strings.Replace(team, `"limit":200`, `"limit":201`, 1),
		strings.Replace(team, `"cursor":"next"`, `"cursor":null`, 1),
		strings.Replace(team, `"cursor":"next"`, `"dateWindow":"unknown"`, 1),
	} {
		result := sendPanoramaMetricRequest(t, server, http.MethodPost, path, invalid, testToken, http.StatusBadRequest)
		if !strings.Contains(result.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid timeline payload returned the wrong error: %s", result.Body)
		}
	}
	if data.input != nil {
		t.Fatal("malformed or application requests reached timeline storage")
	}
	for _, check := range []struct {
		body, code string
		status     int
	}{
		{strings.Replace(team, `"scope":"team"`, `"scope":"personal"`, 1), "invalid_panorama_workload_timeline", http.StatusBadRequest},
		{strings.Replace(personal, "2026-12-02", "2027-12-02", 1), "invalid_panorama_workload_timeline", http.StatusBadRequest},
		{strings.Replace(team, `"next"`, `"`+strings.Repeat("x", 513)+`"`, 1), "invalid_cursor", http.StatusBadRequest},
		{team, "planning_team_unavailable", http.StatusNotFound},
		{team, "stale_query_cursor", http.StatusConflict},
	} {
		data.err = errs.New(check.status, check.code, "")
		result := sendPanoramaMetricRequest(t, server, http.MethodPost, path, check.body, testToken, check.status)
		if data.input == nil || !strings.Contains(result.Body.String(), `"code":"`+check.code+`"`) {
			t.Fatalf("timeline domain error was hidden: %s", result.Body)
		}
	}
	data.err = nil
	personalResult := sendPanoramaMetricRequest(t, server, http.MethodPost, path, personal, testToken, http.StatusOK)
	if data.input.Scope != "" || data.input.Limit != 0 || data.input.TeamIDs != nil || data.input.MemberIDs != nil || data.input.IncludeNodeTasks {
		t.Fatalf("omitted selectors must retain the Store defaults: %+v", data.input)
	}
	if !strings.Contains(personalResult.Body.String(), `"unscheduledCount":0`) || strings.Contains(personalResult.Body.String(), `"nodeTasks"`) {
		t.Fatalf("default response lost the zero unscheduled count or included node tasks: %s", personalResult.Body)
	}
	data.page.Members[0].UnscheduledCount = 1
	data.page.Items = append(data.page.Items, panoramaquery.WorkloadTimelineItem{
		MemberID: "member-a", ProjectID: "project", ProjectName: "Release project", RecordID: "parent", ParentRecordID: "parent",
		RecordTitle: "Release", RecordTypeID: "release", Kind: "node", NodeID: "build", Name: "Build", Status: "active", ScheduleStatus: "unscheduled",
		Segments: []panoramaquery.WorkloadTimelineSegment{},
	}, panoramaquery.WorkloadTimelineItem{
		MemberID: "member-a", ProjectID: "project", ProjectName: "Release project", RecordID: "parent", ParentRecordID: "parent",
		RecordTitle: "Release", RecordTypeID: "release", Kind: "node", NodeID: "verify", Name: "Verify", Status: "active",
		ScheduleStatus: "scheduled", Segments: []panoramaquery.WorkloadTimelineSegment{{StartDate: monday, DueDate: "2026-12-03"}},
		NodeTasks: []panoramaquery.WorkloadTimelineNodeTask{{
			RecordID: "bound", RecordTypeID: "task", Title: "Bound task", Status: "todo", Revision: taskRevision, ScheduleStatus: "scheduled",
			PlannedStartDate: monday, PlannedDueDate: "2026-12-03", DisplayStartDate: monday, DisplayDueDate: wednesday,
			TaskEstimatedMinutes: &estimate, MemberEstimatedMinutes: &memberEstimate, AllocatedMinutes: &taskAllocation,
		}},
	})
	response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, team, testToken, http.StatusOK)
	input := data.input
	if data.view != "portfolio" || data.subject.MemberID() == "" || input.Scope != "team" || input.Search != "Release" ||
		input.DateRange.StartDate != "2026-11-30" || input.DateRange.EndDate != "2026-12-02" || input.Limit != 200 || input.Cursor != "next" ||
		!input.IncludeDirectSubtasks || !input.IncludeNodeTasks || !input.IncludeUnscheduled || !slices.Equal(input.TeamIDs, []string{testPlanningTeamID}) ||
		!slices.Equal(input.MemberIDs, []string{"member-a", "member-b"}) {
		t.Fatalf("timeline criteria changed at the transport boundary: %+v", input)
	}
	var page panoramaquery.PanoramaWorkloadTimelinePage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || page.ViewRevision != readRevision || page.CalendarRevision != 3 ||
		page.NextCursor != "continue" || len(page.Days) != 3 || page.Days[1].Working || len(page.Members) != 1 || len(page.Items) != 3 {
		t.Fatalf("timeline page lost calendar or revisions: %v %s", err, response.Body)
	}
	member, item := page.Members[0], page.Items[0]
	if member.Name != "Alex" || member.ScheduledCount != 2 || member.ScheduledWorkItemCount != 1 || member.IncompleteCount != 1 || member.UnscheduledCount != 1 ||
		member.AllocatedMinutes == nil || *member.AllocatedMinutes != "40" ||
		item.RecordID != "child" || item.ParentRecordID != "parent" || item.ScheduleStatus != "scheduled" || item.AllocatedMinutes == nil || *item.AllocatedMinutes != "40" ||
		len(item.Segments) != 1 || item.Segments[0].DueDate != "2026-12-03" || item.Segments[0].DisplayDueDate != wednesday ||
		!strings.Contains(response.Body.String(), `"allocatedMinutes":"40"`) || item.NodeID != "" {
		t.Fatalf("timeline lost precision, scope or the clipped segment: %s", response.Body)
	}
	blank := page.Items[1]
	if blank.ScheduleStatus != "unscheduled" || blank.Kind != "node" || blank.NodeID != "build" || blank.Status != "active" ||
		blank.Segments == nil || len(blank.Segments) != 0 || blank.PlannedStartDate != "" || blank.PlannedDueDate != "" ||
		blank.EstimatedMinutes != nil || blank.AllocatedMinutes != nil {
		t.Fatalf("blank node lost its identity or invented a schedule: %s", response.Body)
	}
	var fields struct{ Items []map[string]json.RawMessage }
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"plannedStartDate", "plannedDueDate", "estimatedMinutes", "allocatedMinutes"} {
		if _, exists := fields.Items[1][key]; exists {
			t.Fatalf("an unscheduled item leaked a schedule field %s: %s", key, response.Body)
		}
	}
	for _, index := range []int{0, 1} {
		if _, exists := fields.Items[index]["nodeTasks"]; exists {
			t.Fatalf("timeline expanded an item without eligible node tasks: %s", response.Body)
		}
	}
	tasks := page.Items[2].NodeTasks
	if len(tasks) != 1 || tasks[0].RecordID != "bound" || tasks[0].Revision != taskRevision ||
		tasks[0].TaskEstimatedMinutes == nil || *tasks[0].TaskEstimatedMinutes != 60 ||
		tasks[0].MemberEstimatedMinutes == nil || *tasks[0].MemberEstimatedMinutes != 30 ||
		tasks[0].AllocatedMinutes == nil || *tasks[0].AllocatedMinutes != "20" ||
		tasks[0].PlannedDueDate != "2026-12-03" || tasks[0].DisplayDueDate != wednesday {
		t.Fatalf("node task expansion lost edit revision, task estimate, share or original dates: %s", response.Body)
	}
}

func TestPanoramaWorkloadTimelineSavedDefaultsTransport(t *testing.T) {
	data := &panoramaWorkloadTimelineHTTPStore{}
	server := testServer(t, data)
	const path = testPanoramaMetricView + "/workload-timeline:query"
	const dates = `"dateRange":{"startDate":"2026-11-30","endDate":"2026-12-02"}`
	const defaults = `{` + dates + `,"useViewDefaults":true,"search":"Release","limit":12,"cursor":"continue"}`
	for _, preference := range []string{
		`"scope":"personal"`, `"teamIds":["` + testPlanningTeamID + `"]`, `"memberIds":["member-a"]`,
		`"includeDirectSubtasks":false`, `"includeUnscheduled":false`, `"includeNodeTasks":false`, `"onlyScheduledMembers":false`,
		`"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["review"]}]`, `"memberSort":"allocated_minutes_desc"`,
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, path, `{`+dates+`,"useViewDefaults":true,`+preference+`}`, testToken, http.StatusBadRequest)
	}
	for _, invalid := range []string{
		`"useViewDefaults":null`, `"useViewDefaults":"true"`, `"useViewDefaults":true,"useViewDefaults":false`, `"onlyScheduledMembers":"false"`,
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, path, `{`+dates+`,`+invalid+`}`, testToken, http.StatusBadRequest)
	}
	if data.input != nil {
		t.Fatal("invalid saved preferences reached timeline storage")
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, defaults, testToken, http.StatusOK)
	if data.input == nil || !data.input.UseViewDefaults || data.input.Search != "Release" || data.input.Limit != 12 || data.input.Cursor != "continue" {
		t.Fatalf("saved mode lost explicit query controls: %+v", data.input)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, `{`+dates+`,"useViewDefaults":false,"scope":"personal","onlyScheduledMembers":true}`, testToken, http.StatusOK)
	if data.input == nil || data.input.UseViewDefaults || !data.input.OnlyScheduledMembers || data.input.Scope != "personal" {
		t.Fatalf("manual preferences were lost: %+v", data.input)
	}
	data.err = errs.New(http.StatusConflict, "panorama_workload_defaults_unavailable", "")
	response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, defaults, testToken, http.StatusConflict)
	if !strings.Contains(response.Body.String(), `"code":"panorama_workload_defaults_unavailable"`) {
		t.Fatalf("saved default availability error was not forwarded: %s", response.Body)
	}
}

func TestPanoramaWorkloadTimelineNodeFiltersTransport(t *testing.T) {
	data := &panoramaWorkloadTimelineHTTPStore{}
	server := testServer(t, data)
	const path = testPanoramaMetricView + "/workload-timeline:query"
	const dates = `"dateRange":{"startDate":"2026-11-30","endDate":"2026-12-02"}`
	const nodeFilters = `"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["review","verify"]},{"projectId":"p","typeId":"other","nodeIds":["design"]}]`
	for _, invalid := range []string{
		`"nodeFilters":null`, `"nodeFilters":[]`, `"nodeFilters":[null]`,
		`"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["review"],"unexpected":true}]`,
		`"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["review"],"nodeIds":["other"]}]`,
		`"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["review"]},{"projectId":"p","typeId":"t","nodeIds":["verify"]}]`,
		`"nodeFilters":[{"projectId":"p","typeId":"t"}]`,
		`"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":null}]`,
		`"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":[null]}]`,
		`"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["review","review"]}]`,
		`"nodeFilters":[{"projectId":"p","typeId":"t","nodeIds":["not a node ID"]}]`,
		`"memberSort":null`, `"memberSort":""`, `"memberSort":"name_asc"`,
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, `{`+dates+`,`+invalid+`}`, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid selector shape returned the wrong error: %s", response.Body)
		}
	}
	if data.input != nil {
		t.Fatal("invalid node filters or member sort reached timeline storage")
	}
	active := `{` + dates + `,` + nodeFilters + `,"memberSort":"scheduled_work_items_desc"}`
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, active, testToken, http.StatusOK)
	input := data.input
	if input == nil || input.MemberSort != "scheduled_work_items_desc" || len(input.NodeFilters) != 2 ||
		input.NodeFilters[0].ProjectID != "p" || input.NodeFilters[0].TypeID != "t" ||
		!slices.Equal(input.NodeFilters[0].NodeIDs, []string{"review", "verify"}) || input.NodeFilters[1].TypeID != "other" {
		t.Fatalf("node filters or member ordering were lost: %+v", input)
	}
	data.err = errs.New(http.StatusBadRequest, "invalid_panorama_workload_node_filters", "")
	response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, active, testToken, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), `"code":"invalid_panorama_workload_node_filters"`) {
		t.Fatalf("unavailable filter source error was hidden: %s", response.Body)
	}
}

func TestPanoramaWorkloadRequestAcceptsMaximumNodeFilters(t *testing.T) {
	longID := func(index int) string { return strings.Repeat("x", 125) + fmt.Sprintf("%03d", index) }
	nodes := make([]string, 100)
	for index := range nodes {
		nodes[index] = longID(index)
	}
	queryFilters := make([]panoramaquery.WorkloadTimelineNodeFilter, 20)
	filters := make([]viewsmodel.PanoramaWorkloadTimelineNodeFilter, 20)
	sources := make([]viewsmodel.PanoramaViewSource, len(filters))
	for index := range filters {
		id := longID(index)
		queryFilters[index] = panoramaquery.WorkloadTimelineNodeFilter{ProjectID: id, TypeID: id, NodeIDs: nodes}
		filters[index] = viewsmodel.PanoramaWorkloadTimelineNodeFilter{ProjectID: id, TypeID: id, NodeIDs: nodes}
		sources[index] = viewsmodel.PanoramaViewSource{ProjectID: id, TypeID: id}
	}
	body := func(value any) string {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) <= maxRecordValueJSONBody {
			t.Fatalf("fixture should exercise the new body limit, got %d bytes", len(raw))
		}
		return string(raw)
	}
	query := &panoramaWorkloadTimelineHTTPStore{}
	sendPanoramaMetricRequest(t, testServer(t, query), http.MethodPost, testPanoramaMetricView+"/workload-timeline:query",
		body(panoramaquery.WorkloadTimelineInput{NodeFilters: queryFilters, DateRange: panoramaquery.MetricDateRange{
			StartDate: "2026-11-30", EndDate: "2026-12-02",
		}}), testToken, http.StatusOK)
	if query.input == nil || len(query.input.NodeFilters) != 20 || len(query.input.NodeFilters[19].NodeIDs) != 100 {
		t.Fatal("query lost max-sized node filters")
	}
	view := &panoramaQueryTestStore{}
	server := testServer(t, view)
	viewInput := viewsmodel.PanoramaViewInput{Name: "Full timeline", SpaceID: "space", Visibility: "private", Sources: sources,
		WorkloadTimelineDefaults: &viewsmodel.PanoramaWorkloadTimelineDefaults{NodeFilters: filters}}
	sendPanoramaMetricRequest(t, server, http.MethodPost, "/open/v1/panorama-views", body(viewInput), testToken, http.StatusCreated)
	viewEdit := viewsmodel.PanoramaViewEditInput{Revision: testPanoramaSettingsToken, WorkloadTimelineDefaults: viewInput.WorkloadTimelineDefaults}
	sendPanoramaMetricRequest(t, server, http.MethodPut, testPanoramaMetricView, body(viewEdit), testToken, http.StatusOK)
	if saved := view.editInput.WorkloadTimelineDefaults; saved == nil || len(saved.NodeFilters) != 20 || len(saved.NodeFilters[19].NodeIDs) != 100 {
		t.Fatal("view save lost max-sized node filters")
	}
}
