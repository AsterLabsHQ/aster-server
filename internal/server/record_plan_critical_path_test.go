package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	yaml "gopkg.in/yaml.v3"

	contract "github.com/AsterLabsHQ/aster-server/api"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

type recordPlanCriticalPathHTTPStore struct {
	testStore
	recordPlanTestStoreInterface
	calledPlain   bool
	calledOptions *planningbiz.RecordPlanOptions
	err           error
}

func (s *recordPlanCriticalPathHTTPStore) RecordPlan(context.Context, planningmodel.Actor, string, string) (planningbiz.RecordPlan, error) {
	s.calledPlain = true
	return planningbiz.RecordPlan{RecordID: httpTestRecordID, RecordRevision: 1, Rows: []planningbiz.RecordPlanRow{}}, s.err
}

func (s *recordPlanCriticalPathHTTPStore) RecordPlanWithOptions(_ context.Context, _ planningmodel.Actor, _, _ string, options planningbiz.RecordPlanOptions) (planningbiz.RecordPlan, error) {
	s.calledOptions = &options
	if s.err != nil {
		return planningbiz.RecordPlan{}, s.err
	}
	zero := 0
	return planningbiz.RecordPlan{
		RecordID: httpTestRecordID, RecordRevision: 1,
		Rows: []planningbiz.RecordPlanRow{{
			ID: "record:" + httpTestRecordID, RecordID: httpTestRecordID, Kind: "task", Title: "T",
			CriticalPath: &planningbiz.RecordPlanRowCriticalPath{TotalFloatWorkdays: &zero, Critical: true},
		}},
		CriticalPath: &planningbiz.RecordPlanCriticalPath{
			ProjectEndDate: "2026-06-05", CriticalRowCount: 1, CriticalEdges: []planningmodel.RecordPlanCriticalEdge{},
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
	repo.err = &errs.Error{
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
