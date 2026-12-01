package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	contract "ones.local/backend/api"
	"ones.local/backend/internal/store"
)

type recordPlanCriticalPathHTTPStore struct {
	testStore
	calledPlain   bool
	calledOptions *store.RecordPlanOptions
	err           error
}

func (s *recordPlanCriticalPathHTTPStore) RecordPlan(context.Context, store.Principal, string, string) (store.RecordPlan, error) {
	s.calledPlain = true
	return store.RecordPlan{RecordID: httpTestRecordID, RecordRevision: 1, Rows: []store.RecordPlanRow{}}, s.err
}

func (s *recordPlanCriticalPathHTTPStore) RecordPlanWithOptions(_ context.Context, _ store.Principal, _, _ string, options store.RecordPlanOptions) (store.RecordPlan, error) {
	s.calledOptions = &options
	if s.err != nil {
		return store.RecordPlan{}, s.err
	}
	zero := 0
	return store.RecordPlan{
		RecordID: httpTestRecordID, RecordRevision: 1,
		Rows: []store.RecordPlanRow{{
			ID: "record:" + httpTestRecordID, RecordID: httpTestRecordID, Kind: "task", Title: "T",
			CriticalPath: &store.RecordPlanRowCriticalPath{TotalFloatWorkdays: &zero, Critical: true},
		}},
		CriticalPath: &store.RecordPlanCriticalPath{
			ProjectEndDate: "2026-06-05", CriticalRowCount: 1, CriticalEdges: []store.RecordPlanCriticalEdge{},
		},
	}, nil
}

func TestRecordPlanCriticalPathTransport(t *testing.T) {
	repo := &recordPlanCriticalPathHTTPStore{}
	server := signedInTestServer(t, repo)
	base := "/open/v1/projects/project/records/" + httpTestRecordID + "/plan"

	// Invalid query rejected.
	for _, query := range []string{"?criticalPath=yes", "?unknown=1"} {
		res := httptest.NewRecorder()
		server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, base+query, nil))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_query"`) {
			t.Fatalf("invalid query %s was not rejected: %d %s", query, res.Code, res.Body)
		}
	}

	// Default call uses plain RecordPlan.
	res := httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, base, nil))
	if res.Code != http.StatusOK || !repo.calledPlain || repo.calledOptions != nil {
		t.Fatalf("default plan request failed: %d %s", res.Code, res.Body)
	}

	// criticalPath=true uses RecordPlanWithOptions.
	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, base+"?criticalPath=true", nil))
	if res.Code != http.StatusOK || repo.calledOptions == nil || !repo.calledOptions.CriticalPath ||
		!strings.Contains(res.Body.String(), `"criticalRowCount":1`) {
		t.Fatalf("criticalPath=true failed: %d %s", res.Code, res.Body)
	}

	// Cycle error preserves details.rowIds.
	repo.err = &store.Error{
		Code: "plan_dependency_cycle", Message: "cycle", Status: http.StatusConflict,
		Details: map[string]any{"rowIds": []string{"record:" + httpTestRecordID}},
	}
	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, base+"?criticalPath=true", nil))
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"code":"plan_dependency_cycle"`) ||
		!strings.Contains(res.Body.String(), `"rowIds":["record:`+httpTestRecordID+`"]`) {
		t.Fatalf("cycle error details missing: %d %s", res.Code, res.Body)
	}
}

func TestRecordPlanCriticalPathOpenAPI(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &doc); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	for _, name := range []string{"RecordPlanCriticalPath", "RecordPlanRowCriticalPath", "RecordPlanCriticalEdge"} {
		if _, ok := doc.Components.Schemas[name]; !ok {
			t.Errorf("missing OpenAPI schema %s", name)
		}
	}
}
