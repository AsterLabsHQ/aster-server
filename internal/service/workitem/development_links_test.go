package workitem

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

type developmentLinkStub struct {
	stubService
	input  workitembiz.DevelopmentLinkInput
	linkID string
	calls  int
}

func (s *developmentLinkStub) DevelopmentLinks(_ context.Context, _ workitembiz.Actor, projectID, recordID string) ([]workitembiz.DevelopmentLink, error) {
	s.calls++
	return []workitembiz.DevelopmentLink{{ID: "link", RecordID: recordID, Kind: "branch", URL: "https://code.example.com/" + projectID, Title: "login"}}, nil
}

func (s *developmentLinkStub) ReportDevelopmentLink(_ context.Context, _ workitembiz.Actor, _ string, input workitembiz.DevelopmentLinkInput) (workitembiz.DevelopmentLinkReport, error) {
	s.calls, s.input = s.calls+1, input
	return workitembiz.DevelopmentLinkReport{Items: []workitembiz.DevelopmentLink{},
		Rejections: []workitembiz.DevelopmentLinkRejection{{DisplayCode: "REQ-1", Code: "record_not_found"}}}, nil
}

func (s *developmentLinkStub) DeleteDevelopmentLink(_ context.Context, _ workitembiz.Actor, _, _, linkID string) error {
	s.calls, s.linkID = s.calls+1, linkID
	return nil
}

func TestDevelopmentLinkHandlers(t *testing.T) {
	const (
		linkID = "019b76da-a800-7afb-8cc7-19e3a0ae7731"
		record = "/api/v1/projects/proj/records/019b76da-a800-7afb-8cc7-19e3a0ae7732/development-links"
		report = "/api/v1/projects/proj/development-links:report"
	)
	svc := &developmentLinkStub{}
	srv := newTestServer(t, svc, &stubProjectReader{}, testActor(t))
	for _, test := range []struct {
		method, path, body string
		status, calls      int
		contains           string
	}{
		{http.MethodGet, record, "", http.StatusOK, 1, `"items":[{"id":"link"`},
		{http.MethodPost, report, `{"kind":"branch","url":"https://code.example.com","title":"login","displayCodes":["REQ-1"]}`, http.StatusOK, 1,
			`{"items":[],"rejections":[{"displayCode":"REQ-1","code":"record_not_found"}]}`},
		{http.MethodDelete, record + "/" + linkID, "", http.StatusNoContent, 1, ""},
		{http.MethodDelete, record + "/not-a-uuid", "", http.StatusBadRequest, 0, "invalid_identifier"},
	} {
		svc.calls = 0
		req := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		if test.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if res.Code != test.status || svc.calls != test.calls || !strings.Contains(res.Body.String(), test.contains) {
			t.Errorf("%s %s %s: HTTP %d %s after %d calls", test.method, test.path, test.body, res.Code, res.Body, svc.calls)
		}
	}
	if svc.linkID != linkID || svc.input.Kind != "branch" || svc.input.Title != "login" || len(svc.input.DisplayCodes) != 1 {
		t.Errorf("lost input: %q %+v", svc.linkID, svc.input)
	}
}
