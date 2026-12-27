package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const testPlanningTeamPath = "/open/v1/planning-teams"

const testPlanningTeamID = "01978c05-7d00-7000-8000-000000000001"

const testOtherPlanningTeamID = "01978c05-7d00-7000-8000-000000000002"

type planningTeamHTTPStore struct {
	testStore
	actor   testworld.Actor
	spaceID string
	teamID  string
	created *planningbiz.CreatePlanningTeamInput
	updated *planningbiz.UpdatePlanningTeamInput
}

func (s *planningTeamHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *planningTeamHTTPStore) PlanningTeams(_ context.Context, subject authz.Subject, spaceID string) ([]planningbiz.PlanningTeamSummary, error) {
	s.actor, s.spaceID = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID()}, spaceID
	if spaceID == "empty" {
		return nil, nil
	}
	return []planningbiz.PlanningTeamSummary{samplePlanningTeam().PlanningTeamSummary}, nil
}

func (s *planningTeamHTTPStore) PlanningTeam(_ context.Context, subject authz.Subject, id string) (planningbiz.PlanningTeam, error) {
	s.actor, s.teamID = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID()}, id
	if id != testPlanningTeamID {
		return planningbiz.PlanningTeam{}, &errs.Error{Code: "planning_team_not_found", Status: http.StatusNotFound}
	}
	return samplePlanningTeam(), nil
}

func (s *planningTeamHTTPStore) CreatePlanningTeam(_ context.Context, subject authz.Subject, requestID string, input planningbiz.CreatePlanningTeamInput) (planningbiz.PlanningTeam, error) {
	s.actor, s.created = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}, &input
	return samplePlanningTeam(), nil
}

func (s *planningTeamHTTPStore) UpdatePlanningTeam(_ context.Context, subject authz.Subject, requestID, id string, input planningbiz.UpdatePlanningTeamInput) (planningbiz.PlanningTeam, error) {
	s.actor, s.teamID, s.updated = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}, id, &input
	if input.Revision != 1 {
		return planningbiz.PlanningTeam{}, &errs.Error{Code: "stale_planning_team_revision", Status: http.StatusConflict}
	}
	team := samplePlanningTeam()
	team.Active, team.Revision = input.Active, 2
	team.MemberIDs, team.DepartmentIDs, team.SpaceIDs = []string{}, []string{testOtherPlanningTeamID}, []string{"home"}
	return team, nil
}

func samplePlanningTeam() planningbiz.PlanningTeam {
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	return planningbiz.PlanningTeam{
		PlanningTeamSummary: planningbiz.PlanningTeamSummary{ID: testPlanningTeamID, Name: "Delivery", Visibility: "members", Active: true, Revision: 1, CreatedAt: now, UpdatedAt: now},
		SpaceIDs:            []string{"home"}, MemberIDs: []string{"roster-member"}, DepartmentIDs: []string{},
	}
}

func TestPlanningTeamDirectoryTransport(t *testing.T) {
	data := &planningTeamHTTPStore{}
	server := testServer(t, data)
	const details = testPlanningTeamPath + "/" + testPlanningTeamID
	const create = `{"name":"Delivery","visibility":"members","memberIds":["roster-member"],"spaceIds":["home"]}`
	const update = `{"name":"Delivery","visibility":"members","departmentIds":["` + testOtherPlanningTeamID + `"],"spaceIds":["home"],"revision":1,"active":false}`
	for _, query := range []string{`?spaceId=`, `?spaceId=home&spaceId=other`, `?tenantId=foreign`, `?spaceId=%2F`, `?spaceId=%zz`} {
		r := sendPanoramaMetricRequest(t, server, http.MethodGet, testPlanningTeamPath+query, "", testToken, http.StatusBadRequest)
		if !strings.Contains(r.Body.String(), `"code":"invalid_query"`) {
			t.Fatalf("invalid discovery scope reached storage: %s", r.Body)
		}
	}
	for _, call := range []struct{ method, path, body string }{
		{http.MethodGet, testPlanningTeamPath, ""},
		{http.MethodPost, testPlanningTeamPath, create},
		{http.MethodGet, details, ""},
		{http.MethodPut, details, update},
	} {
		sendPanoramaMetricRequest(t, server, call.method, call.path, call.body, oauthTestAccessToken, http.StatusForbidden)
	}
	if data.actor.MemberID != "" || data.created != nil || data.updated != nil || data.teamID != "" {
		t.Fatal("an invalid discovery or application request reached the directory")
	}
	for _, path := range []string{testPlanningTeamPath, testPlanningTeamPath + `?spaceId=home`} {
		list := sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusOK)
		var result itemList[planningbiz.PlanningTeamSummary]
		if json.Unmarshal(list.Body.Bytes(), &result) != nil || len(result.Items) != 1 || result.Items[0].ID != testPlanningTeamID {
			t.Fatalf("invalid planning team summary: %s", list.Body)
		}
		for _, hidden := range []string{`"memberIds"`, `"departmentIds"`, `"spaceIds"`, `roster-member`} {
			if strings.Contains(list.Body.String(), hidden) {
				t.Fatalf("a team list leaked roster origins: %s", list.Body)
			}
		}
	}
	if data.spaceID != "home" {
		t.Fatalf("space scope lost in dispatch: %q", data.spaceID)
	}
	empty := sendPanoramaMetricRequest(t, server, http.MethodGet, testPlanningTeamPath+`?spaceId=empty`, "", testToken, http.StatusOK)
	if !strings.Contains(empty.Body.String(), `"items":[]`) {
		t.Fatalf("empty discovery did not use an array: %s", empty.Body)
	}
	for _, invalid := range []struct{ original, replacement string }{
		{`"members"`, `null`},
		{`["home"]`, `null`},
		{`["home"]`, `["home","home"]`},
		{`["home"]`, `[null]`},
		{`"memberIds":["roster-member"]`, `"departmentIds":["uncanonical"]`},
		{`"name":"Delivery"`, `"name":"Delivery","name":"duplicate"`},
		{`"name":"Delivery"`, `"name":"Delivery","active":false`},
	} {
		body := strings.Replace(create, invalid.original, invalid.replacement, 1)
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, testPlanningTeamPath, body, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid team create had wrong error: %s", response.Body)
		}
	}
	for _, body := range []string{
		strings.Replace(update, `,"active":false`, ``, 1),
		strings.Replace(update, `"active":false`, `"active":null`, 1),
		strings.Replace(update, `"revision":1`, `"revision":0`, 1),
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPut, details, body, testToken, http.StatusBadRequest)
	}
	if data.created != nil || data.updated != nil {
		t.Fatal("invalid payload reached a directory write")
	}
	sendPanoramaMetricRequest(t, server, http.MethodGet, testPlanningTeamPath+"/invalid-team", "", testToken, http.StatusBadRequest)
	sendPanoramaMetricRequest(t, server, http.MethodGet, testPlanningTeamPath+"/"+testOtherPlanningTeamID, "", testToken, http.StatusNotFound)
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, testPlanningTeamPath, create, testToken, http.StatusCreated)
	if created.Header().Get("Location") != details || data.created == nil || data.created.Visibility != "members" || len(data.created.MemberIDs) != 1 {
		t.Fatalf("invalid create response or dispatch: %s", created.Body)
	}
	detail := sendPanoramaMetricRequest(t, server, http.MethodGet, details, "", testToken, http.StatusOK)
	if !strings.Contains(detail.Body.String(), `"memberIds":["roster-member"]`) || !strings.Contains(detail.Body.String(), `"departmentIds":[]`) {
		t.Fatalf("directory detail lost its explicit roster origins: %s", detail.Body)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPut, details, strings.Replace(update, `"revision":1`, `"revision":3`, 1), testToken, http.StatusConflict)
	updated := sendPanoramaMetricRequest(t, server, http.MethodPut, details, update, testToken, http.StatusOK)
	if data.updated == nil || data.updated.Active || data.updated.Revision != 1 ||
		!strings.Contains(updated.Body.String(), `"active":false`) || !strings.Contains(updated.Body.String(), `"revision":2`) {
		t.Fatalf("full update did not pass the explicit inactive setting: %s", updated.Body)
	}
}

func TestPanoramaMetricPlanningTeamTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drill = testPanoramaMetricView + "/metrics:drilldown"
	const readRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const drillInput = `{"keys":[],"measureId":"count","viewRevision":"` + readRevision + `"`
	const selectedIDs = `["` + testPlanningTeamID + `","` + testOtherPlanningTeamID + `"]`
	const query = `{"object":"work_item_team_workload","teamIds":` + selectedIDs + `,"measures":[` + testPanoramaCountMeasure + `]}`
	for _, bad := range []string{`[]`, `null`, `"` + testPlanningTeamID + `"`, `[null]`, `["invalid"]`,
		`["` + strings.ToUpper(testPlanningTeamID) + `"]`, `["` + testPlanningTeamID + `","` + testPlanningTeamID + `"]`} {
		body := strings.Replace(query, selectedIDs, bad, 1)
		for _, request := range []struct{ path, body string }{
			{metrics, body},
			{charts, `{"name":"Selected team","display":{"type":"table"},"query":` + body + `}`},
			{drill, drillInput + `,"query":` + body + `}`},
		} {
			r := sendPanoramaMetricRequest(t, server, http.MethodPost, request.path, request.body, testToken, http.StatusBadRequest)
			if !strings.Contains(r.Body.String(), `"code":"invalid_json"`) {
				t.Fatalf("malformed team selector did not return invalid_json: %s", r.Body)
			}
		}
	}
	if data.input != nil || data.adHoc != nil || data.chart.Query != nil {
		t.Fatal("malformed team selector reached metric storage")
	}
	for _, check := range []struct {
		body, code string
		status     int
	}{
		{strings.Replace(query, "work_item_team_workload", "work_item_personal_workload", 1), "invalid_panorama_metric_query", http.StatusBadRequest},
		{query, "planning_team_unavailable", http.StatusNotFound},
	} {
		data.adHocError = &errs.Error{Code: check.code, Status: check.status}
		r := sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, check.body, testToken, check.status)
		if data.adHoc == nil || !strings.Contains(r.Body.String(), `"code":"`+check.code+`"`) {
			t.Fatalf("planning team domain error was hidden: %s", r.Body)
		}
	}
	data.adHocError = nil
	ids := []string{testPlanningTeamID, testOtherPlanningTeamID}
	for _, object := range []string{"work_item_team_workload", "node_team_workload"} {
		body := strings.Replace(query, "work_item_team_workload", object, 1)
		sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, body, testToken, http.StatusOK)
		if data.adHoc.Object != object || !slices.Equal(data.adHoc.TeamIDs, ids) {
			t.Fatalf("team workload lost specified team IDs: %+v", data.adHoc)
		}
	}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Selected team","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusCreated)
	if !strings.Contains(created.Body.String(), `"teamIds":`+selectedIDs) {
		t.Fatalf("saved workload chart lost its team selector: %s", created.Body)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, drill, drillInput+`,"query":`+query+`}`, testToken, http.StatusOK)
	if data.input.Query == nil || !slices.Equal(data.input.Query.TeamIDs, ids) {
		t.Fatalf("ad hoc drill lost the selected team IDs: %+v", data.input)
	}
	data.chart.Revision = 5
	sendPanoramaMetricRequest(t, server, http.MethodPost, chart+":drilldown", drillInput+`,"chartRevision":5}`, testToken, http.StatusOK)
	allTeamsQuery := strings.Replace(query, `,"teamIds":`+selectedIDs, "", 1)
	updated := sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"All eligible members","revision":5,"display":{"type":"table"},"query":`+allTeamsQuery+`}`, testToken, http.StatusOK)
	if data.chart.Query == nil || data.chart.Query.TeamIDs != nil || strings.Contains(updated.Body.String(), `"teamIds"`) {
		t.Fatalf("replacing a chart query did not clear its selector: %s", updated.Body)
	}
}
