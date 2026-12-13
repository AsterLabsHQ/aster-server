package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

const personalPlanTestRecordRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const personalPlanTestRevision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type recordNodePersonalPlanTestStore struct {
	testStore
	actor  planningmodel.Actor
	node   string
	input  planningmodel.UpdateRecordNodePersonalPlanInput
	reads  int
	writes int
}

func (s *recordNodePersonalPlanTestStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *recordNodePersonalPlanTestStore) GetRecordNodePersonalPlan(_ context.Context, actor planningmodel.Actor, _, _, node string) (planningmodel.RecordNodePersonalPlan, error) {
	s.actor, s.node = actor, node
	s.reads++
	return planningmodel.RecordNodePersonalPlan{Mode: planningmodel.NodeScheduleModePerPerson, RecordRevision: personalPlanTestRecordRevision,
		Revision: personalPlanTestRevision}, nil
}

func (s *recordNodePersonalPlanTestStore) UpdateRecordNodePersonalPlan(_ context.Context, actor planningmodel.Actor, _, _, node string, input planningmodel.UpdateRecordNodePersonalPlanInput) (planningmodel.RecordNodePersonalPlan, error) {
	s.actor, s.node, s.input = actor, node, input
	s.writes++
	return planningmodel.RecordNodePersonalPlan{Mode: planningmodel.NodeScheduleModePerPerson, RecordRevision: input.RecordRevision, Revision: input.Revision}, nil
}

func TestRecordNodePersonalPlanHTTP(t *testing.T) {
	data := &recordNodePersonalPlanTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/nodes/review/personal-plan"
	request := func(method, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, body, response.Code, want, response.Body)
		}
		return response
	}
	response := request(http.MethodGet, oauthTestAccessToken, "", http.StatusOK)
	if data.reads != 1 || !data.actor.IsApplication() || data.actor.Bearer.TokenDigest() == [32]byte{} || data.node != "review" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected application read: %+v", data)
	}
	var plan planningmodel.RecordNodePersonalPlan
	if err := json.Unmarshal(response.Body.Bytes(), &plan); err != nil ||
		plan.RecordRevision != personalPlanTestRecordRevision || plan.Revision != personalPlanTestRevision {
		t.Fatalf("GET did not encode the opaque revisions: %s", response.Body)
	}
	const revisions = `{"recordRevision":"` + personalPlanTestRecordRevision + `","revision":"` + personalPlanTestRevision + `"`
	const clear = revisions + `,"schedule":null}`
	request(http.MethodPut, oauthTestAccessToken, clear, http.StatusForbidden)
	for _, body := range []string{
		`{"revision":"` + personalPlanTestRevision + `","schedule":null}`,
		`{"recordRevision":"` + personalPlanTestRecordRevision + `","schedule":null}`,
		`{"recordRevision":5,"revision":"` + personalPlanTestRevision + `","schedule":null}`,
		`{"recordRevision":"` + personalPlanTestRecordRevision + `","revision":0,"schedule":null}`,
		`{"recordRevision":"` + personalPlanTestRecordRevision + `","revision":"invalid","schedule":null}`,
		revisions + `}`,
		revisions + `,"mode":"per_person","schedule":null}`,
		revisions + `,"mode":"automatic"}`,
		revisions + `,"schedule":{}}`,
		revisions + `,"schedule":{"dueDate":null}}`,
		revisions + `,"schedule":{"estimateMinutes":1,"estimateMinutes":2}}`,
		revisions + `,"schedule":null,"memberId":"someone-else"}`,
	} {
		request(http.MethodPut, testToken, body, http.StatusBadRequest)
	}
	if data.writes != 0 {
		t.Fatalf("unauthorized or invalid command reached the store: %d", data.writes)
	}
	request(http.MethodPut, testToken, clear, http.StatusOK)
	if !data.input.ScheduleSet || data.input.Schedule != nil || data.input.RecordRevision != personalPlanTestRecordRevision ||
		data.input.Revision != personalPlanTestRevision || data.actor.MemberID() != "member" {
		t.Fatalf("clear semantics changed: %+v", data.input)
	}
	request(http.MethodPut, testToken, revisions+`,"schedule":{"estimateMinutes":0}}`, http.StatusOK)
	if !data.input.ScheduleSet || data.input.Schedule == nil || data.input.Schedule.EstimateMinutes == nil || *data.input.Schedule.EstimateMinutes != 0 {
		t.Fatalf("zero estimate lost: %+v", data.input)
	}
	request(http.MethodPut, testToken, revisions+`,"mode":"node_total"}`, http.StatusOK)
	if data.input.ScheduleSet || data.input.Mode != planningmodel.NodeScheduleModeNodeTotal {
		t.Fatalf("mode command changed: %+v", data.input)
	}
	request(http.MethodPut, testToken, revisions+`,"mode":"dynamic"}`, http.StatusOK)
	if data.input.ScheduleSet || data.input.Mode != planningmodel.NodeScheduleModeDynamic {
		t.Fatalf("dynamic mode command changed: %+v", data.input)
	}
}
