package workitem

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestSprintHandlers(t *testing.T) {
	const (
		sprintID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
		targetID = "019b76da-a800-7afb-8cc7-19e3a0ae7725"
		itemID   = "019b76da-a800-7afb-8cc7-19e3a0ae7726"
	)
	rev := workitembiz.WorkItemRevision(strings.Repeat("a", 64))

	projects := &stubProjectReader{
		sprintPage: workitemquery.ProjectSprintPage{
			Items: []workitemquery.SprintSummary{{
				ID: sprintID, Title: "Sprint 1", TypeID: "iteration", Status: "active", State: "active",
				ItemCount: 3, CompletedItemCount: 1, EstimateMinutes: 180, CompletedEstimateMinutes: 60,
			}},
		},
		sprintReport: workitemquery.SprintReport{
			Sprint:    workitemquery.SprintSummary{ID: sprintID, Title: "Sprint 1", TypeID: "iteration", Status: "active", State: "active"},
			Committed: workitemquery.SprintScopeTotals{ItemCount: 2, EstimateMinutes: 120},
			Items:     []workitemquery.SprintReportItem{{ID: itemID, Title: "Story", TypeID: "requirement", Status: "todo", StatusCategory: "todo", Scope: "initial"}},
		},
	}
	svc := &stubService{
		moveSprintResult: workitembiz.MoveSprintItemsResult{
			Moved:    []string{itemID},
			Skipped:  []workitembiz.MoveSprintItemsSkipped{},
			Revision: rev,
		},
	}
	srv := newTestServer(t, svc, projects, testActor(t))

	// ListProjectSprints valid query and invalid state/limit.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/proj-1/sprints?typeId=iteration&state=active&limit=20", nil))
	if rec.Code != http.StatusOK || projects.lastProjectID != "proj-1" ||
		projects.lastSprintQuery.TypeID != "iteration" || projects.lastSprintQuery.State != "active" || projects.lastSprintQuery.Limit != 20 {
		t.Fatalf("unexpected list sprints response: HTTP %d %s query=%+v", rec.Code, rec.Body, projects.lastSprintQuery)
	}
	for _, path := range []string{
		"/api/v1/projects/proj-1/sprints?state=bogus",
		"/api/v1/projects/proj-1/sprints?limit=101",
		"/api/v1/projects/proj-1/sprints?unknown=1",
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", path, rec.Code, rec.Body)
		}
	}

	// GetSprintReport valid and invalid recordId.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/proj-1/records/"+sprintID+"/sprint-report", nil))
	if rec.Code != http.StatusOK || projects.lastRecordID != sprintID {
		t.Fatalf("unexpected sprint report response: HTTP %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "hiddenItemCount") {
		t.Fatalf("sprint report must not return hiddenItemCount: %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/proj-1/records/not-a-uuid/sprint-report", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid recordId, got %d %s", rec.Code, rec.Body)
	}

	// MoveSprintItems valid request and invalid body cases.
	body, _ := json.Marshal(map[string]any{
		"revision":       string(rev),
		"targetSprintId": targetID,
		"recordIds":      []string{itemID},
	})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/proj-1/records/"+sprintID+":move-sprint-items", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || svc.lastMoveSprintInput.TargetSprintID != targetID ||
		svc.lastMoveSprintInput.RecordIDs == nil || len(*svc.lastMoveSprintInput.RecordIDs) != 1 {
		t.Fatalf("unexpected move sprint items response: HTTP %d %s input=%+v", rec.Code, rec.Body, svc.lastMoveSprintInput)
	}
	for _, badBody := range []string{
		`{"revision":"bad"}`,
		`{"revision":"` + string(rev) + `","targetSprintId":"bad"}`,
		`{"revision":"` + string(rev) + `","recordIds":[]}`,
		`{"revision":"` + string(rev) + `","recordIds":["` + itemID + `","` + itemID + `"]}`,
	} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/proj-1/records/"+sprintID+":move-sprint-items", strings.NewReader(badBody))
		req.Header.Set("Content-Type", "application/json")
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", badBody, rec.Code, rec.Body)
		}
	}
}
