package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	contract "ones.local/backend/api"
	planningapi "ones.local/backend/internal/api/planning"
	"ones.local/backend/internal/contracts/planningcontract"
	domainplanning "ones.local/backend/internal/domain/planning"
)

type recordPlanBaselineHTTPStore struct {
	testStore
	recordPlanTestStoreInterface
	planningapi.RecordPlanDraftStore
	created      domainplanning.CreateRecordPlanBaselineInput
	updated      domainplanning.UpdateRecordPlanBaselineInput
	batchCreated domainplanning.BatchCreateRecordPlanBaselinesInput
	published    domainplanning.PublishRecordPlanDraftInput
	compared     domainplanning.CompareRecordPlanBaselinesInput
	planOptions  *domainplanning.RecordPlanOptions
	deleted      bool
}

func (s *recordPlanBaselineHTTPStore) ListRecordPlanBaselines(context.Context, planningcontract.Actor, string, string) (domainplanning.RecordPlanBaselineList, error) {
	return domainplanning.RecordPlanBaselineList{Enabled: true, CanEdit: true, Items: []domainplanning.RecordPlanBaselineSummary{}}, nil
}

func (s *recordPlanBaselineHTTPStore) RecordPlanBaseline(context.Context, planningcontract.Actor, string, string, string) (domainplanning.RecordPlanBaseline, error) {
	return domainplanning.RecordPlanBaseline{
		RecordPlanBaselineSummary: domainplanning.RecordPlanBaselineSummary{
			ID: httpTestPeerRecordID, RecordID: httpTestRecordID, Name: "V1", RecordRevision: 1,
			CreatedAt: time.Unix(1700000000, 0).UTC(), UpdatedAt: time.Unix(1700000000, 0).UTC(),
		},
		Rows: []domainplanning.RecordPlanBaselineRow{},
	}, nil
}

func (s *recordPlanBaselineHTTPStore) CreateRecordPlanBaseline(_ context.Context, _ planningcontract.Actor, _, recordID string, input domainplanning.CreateRecordPlanBaselineInput) (domainplanning.RecordPlanBaselineSummary, error) {
	s.created = input
	return domainplanning.RecordPlanBaselineSummary{
		ID: httpTestPeerRecordID, RecordID: recordID, Name: input.Name, Description: input.Description, RecordRevision: 1,
		CreatedAt: time.Unix(1700000000, 0).UTC(), UpdatedAt: time.Unix(1700000000, 0).UTC(),
	}, nil
}

func (s *recordPlanBaselineHTTPStore) UpdateRecordPlanBaseline(_ context.Context, _ planningcontract.Actor, _, recordID, baselineID string, input domainplanning.UpdateRecordPlanBaselineInput) (domainplanning.RecordPlanBaselineSummary, error) {
	s.updated = input
	name := "V1"
	if input.Name != nil {
		name = *input.Name
	}
	return domainplanning.RecordPlanBaselineSummary{
		ID: baselineID, RecordID: recordID, Name: name, RecordRevision: 1,
		CreatedAt: time.Unix(1700000000, 0).UTC(), UpdatedAt: time.Unix(1700000000, 0).UTC(),
	}, nil
}

func (s *recordPlanBaselineHTTPStore) DeleteRecordPlanBaseline(context.Context, planningcontract.Actor, string, string, string) error {
	s.deleted = true
	return nil
}

func (s *recordPlanBaselineHTTPStore) BatchCreateRecordPlanBaselines(_ context.Context, _ planningcontract.Actor, _ string, input domainplanning.BatchCreateRecordPlanBaselinesInput) (domainplanning.BatchCreateRecordPlanBaselinesResult, error) {
	s.batchCreated = input
	return domainplanning.BatchCreateRecordPlanBaselinesResult{
		Items: []planningcontract.BatchCreateRecordPlanBaselineItem{{RecordID: input.RecordIDs[0]}},
	}, nil
}

func (s *recordPlanBaselineHTTPStore) PublishRecordPlanDraft(_ context.Context, _ planningcontract.Actor, _, _ string, input domainplanning.PublishRecordPlanDraftInput) (domainplanning.RecordPlanDraftPublishResult, error) {
	s.published = input
	return domainplanning.RecordPlanDraftPublishResult{Revision: domainplanning.RecordPlanDraftRevision(strings.Repeat("b", 64))}, nil
}

func (s *recordPlanBaselineHTTPStore) CompareRecordPlanBaselines(_ context.Context, _ planningcontract.Actor, _, recordID string, input domainplanning.CompareRecordPlanBaselinesInput) (domainplanning.RecordPlanBaselineCompareResult, error) {
	s.compared = input
	return domainplanning.RecordPlanBaselineCompareResult{
		BaseBaseline: domainplanning.RecordPlanBaselineSummary{
			ID: input.BaselineID, RecordID: recordID, Name: "V1", RecordRevision: 1,
			CreatedAt: time.Unix(1700000000, 0).UTC(), UpdatedAt: time.Unix(1700000000, 0).UTC(),
		},
		Rows: []domainplanning.RecordPlanBaselineCompareRow{},
	}, nil
}

func (s *recordPlanBaselineHTTPStore) RecordPlanWithOptions(_ context.Context, _ planningcontract.Actor, _, recordID string, options domainplanning.RecordPlanOptions) (domainplanning.RecordPlan, error) {
	s.planOptions = &options
	return domainplanning.RecordPlan{RecordID: recordID, RecordRevision: 1, Rows: []domainplanning.RecordPlanRow{}}, nil
}

func TestRecordPlanBaselineTransportAndValidation(t *testing.T) {
	repo := &recordPlanBaselineHTTPStore{}
	server := signedInTestServer(t, repo)
	base := "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/baselines"
	draftRevision := strings.Repeat("c", 64)

	// Invalid payloads rejected.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, base, `{}`},
		{http.MethodPost, base, `{"name":null}`},
		{http.MethodPost, base, `{"name":"V1","extra":1}`},
		{http.MethodPatch, base + "/" + httpTestPeerRecordID, `{}`},
		{http.MethodPatch, base + "/" + httpTestPeerRecordID, `{"name":null}`},
		{http.MethodPost, "/open/v1/projects/project/plan-baselines:batch-create", `{"recordIds":[],"name":"V1"}`},
		{http.MethodPost, "/open/v1/projects/project/plan-baselines:batch-create", `{"recordIds":["bad-id"],"name":"V1"}`},
		{http.MethodPost, "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/draft:publish",
			`{"revision":"` + draftRevision + `","previewHash":"` + strings.Repeat("a", 64) + `","createBaseline":{"description":"missing name"}}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("malformed request %s %s (%s) accepted: %d %s", tc.method, tc.path, tc.body, res.Code, res.Body)
		}
	}

	// Valid CRUD + batch + draft publish with createBaseline.
	postReq := httptest.NewRequest(http.MethodPost, base, strings.NewReader(`{"name":"基线 V1","description":"发布前快照"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postRes := httptest.NewRecorder()
	server.ServeHTTP(postRes, postReq)
	if postRes.Code != http.StatusCreated || repo.created.Name != "基线 V1" {
		t.Fatalf("create baseline failed: %d %s", postRes.Code, postRes.Body)
	}

	listRes := httptest.NewRecorder()
	server.ServeHTTP(listRes, httptest.NewRequest(http.MethodGet, base, nil))
	if listRes.Code != http.StatusOK || !strings.Contains(listRes.Body.String(), `"enabled":true`) {
		t.Fatalf("list baselines failed: %d %s", listRes.Code, listRes.Body)
	}

	getRes := httptest.NewRecorder()
	server.ServeHTTP(getRes, httptest.NewRequest(http.MethodGet, base+"/"+httpTestPeerRecordID, nil))
	if getRes.Code != http.StatusOK || !strings.Contains(getRes.Body.String(), `"name":"V1"`) {
		t.Fatalf("get baseline failed: %d %s", getRes.Code, getRes.Body)
	}

	patchReq := httptest.NewRequest(http.MethodPatch, base+"/"+httpTestPeerRecordID, strings.NewReader(`{"name":"基线 V2"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchRes := httptest.NewRecorder()
	server.ServeHTTP(patchRes, patchReq)
	if patchRes.Code != http.StatusOK || repo.updated.Name == nil || *repo.updated.Name != "基线 V2" {
		t.Fatalf("update baseline failed: %d %s", patchRes.Code, patchRes.Body)
	}

	delRes := httptest.NewRecorder()
	server.ServeHTTP(delRes, httptest.NewRequest(http.MethodDelete, base+"/"+httpTestPeerRecordID, nil))
	if delRes.Code != http.StatusNoContent || !repo.deleted {
		t.Fatalf("delete baseline failed: %d %s", delRes.Code, delRes.Body)
	}

	batchReq := httptest.NewRequest(http.MethodPost, "/open/v1/projects/project/plan-baselines:batch-create",
		strings.NewReader(`{"recordIds":["`+httpTestRecordID+`"],"name":"季度基线"}`))
	batchReq.Header.Set("Content-Type", "application/json")
	batchRes := httptest.NewRecorder()
	server.ServeHTTP(batchRes, batchReq)
	if batchRes.Code != http.StatusOK || len(repo.batchCreated.RecordIDs) != 1 {
		t.Fatalf("batch create failed: %d %s", batchRes.Code, batchRes.Body)
	}

	pubReq := httptest.NewRequest(http.MethodPost, "/open/v1/projects/project/records/"+httpTestRecordID+"/plan/draft:publish",
		strings.NewReader(`{"revision":"`+draftRevision+`","previewHash":"`+strings.Repeat("a", 64)+`","createBaseline":{"name":"草稿基线"}}`))
	pubReq.Header.Set("Content-Type", "application/json")
	pubRes := httptest.NewRecorder()
	server.ServeHTTP(pubRes, pubReq)
	if pubRes.Code != http.StatusOK || string(repo.published.Revision) != draftRevision || repo.published.CreateBaseline == nil ||
		repo.published.CreateBaseline.Name != "草稿基线" {
		t.Fatalf("draft publish with createBaseline failed: %d %s", pubRes.Code, pubRes.Body)
	}

	// Compare baselines validation and happy path.
	for _, bad := range []string{
		`{}`,
		`{"baselineId":"bad"}`,
		`{"baselineId":"` + httpTestPeerRecordID + `","minVarianceWorkdays":-1}`,
		`{"baselineId":"` + httpTestPeerRecordID + `","rowKinds":["invalid"]}`,
	} {
		req := httptest.NewRequest(http.MethodPost, base+":compare", strings.NewReader(bad))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("malformed compare body %s accepted: %d %s", bad, res.Code, res.Body)
		}
	}
	cmpReq := httptest.NewRequest(http.MethodPost, base+":compare",
		strings.NewReader(`{"baselineId":"`+httpTestPeerRecordID+`","changedOnly":true,"minVarianceWorkdays":1,"rowKinds":["task","node"]}`))
	cmpReq.Header.Set("Content-Type", "application/json")
	cmpRes := httptest.NewRecorder()
	server.ServeHTTP(cmpRes, cmpReq)
	if cmpRes.Code != http.StatusOK || repo.compared.BaselineID != httpTestPeerRecordID || !repo.compared.ChangedOnly {
		t.Fatalf("compare baselines failed: %d %s", cmpRes.Code, cmpRes.Body)
	}

	// Plan read with baselineId overlay query parameter.
	badOverlay := httptest.NewRecorder()
	server.ServeHTTP(badOverlay, httptest.NewRequest(http.MethodGet, "/open/v1/projects/project/records/"+httpTestRecordID+"/plan?baselineId=not-a-uuid", nil))
	if badOverlay.Code != http.StatusBadRequest || !strings.Contains(badOverlay.Body.String(), `"code":"invalid_query"`) {
		t.Fatalf("invalid baselineId query accepted: %d %s", badOverlay.Code, badOverlay.Body)
	}
	okOverlay := httptest.NewRecorder()
	server.ServeHTTP(okOverlay, httptest.NewRequest(http.MethodGet, "/open/v1/projects/project/records/"+httpTestRecordID+"/plan?criticalPath=true&baselineId="+httpTestPeerRecordID, nil))
	if okOverlay.Code != http.StatusOK || repo.planOptions == nil || !repo.planOptions.CriticalPath || repo.planOptions.BaselineID != httpTestPeerRecordID {
		t.Fatalf("plan with baselineId overlay failed: %d %s", okOverlay.Code, okOverlay.Body)
	}
}

func TestRecordPlanBaselineOpenAPI(t *testing.T) {
	var doc struct {
		Paths      map[string]map[string]any `yaml:"paths"`
		Components struct {
			Schemas map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &doc); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	for _, op := range []struct{ path, method string }{
		{"/open/v1/projects/{projectId}/records/{recordId}/plan/baselines", "get"},
		{"/open/v1/projects/{projectId}/records/{recordId}/plan/baselines", "post"},
		{"/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", "get"},
		{"/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", "patch"},
		{"/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", "delete"},
		{"/open/v1/projects/{projectId}/records/{recordId}/plan/baselines:compare", "post"},
		{"/open/v1/projects/{projectId}/plan-baselines:batch-create", "post"},
	} {
		if _, ok := doc.Paths[op.path][op.method]; !ok {
			t.Errorf("missing OpenAPI operation %s %s", op.method, op.path)
		}
	}
	for _, name := range []string{
		"ProjectWorkItemBaselinePolicy", "CreateRecordPlanBaselineInput", "UpdateRecordPlanBaselineInput",
		"BatchCreateRecordPlanBaselinesInput", "RecordPlanBaselineSummary", "RecordPlanBaselineList",
		"RecordPlanBaselineRow", "RecordPlanBaseline", "BatchCreateRecordPlanBaselineItem", "BatchCreateRecordPlanBaselinesResult",
		"CompareRecordPlanBaselinesInput", "RecordPlanBaselineCompareRow", "RecordPlanBaselineCompareSummary", "RecordPlanBaselineCompareResult",
	} {
		if _, ok := doc.Components.Schemas[name]; !ok {
			t.Errorf("missing OpenAPI schema %s", name)
		}
	}
}
