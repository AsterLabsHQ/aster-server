package workitem

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecordCommentReactionHandlers(t *testing.T) {
	const id = "019b76da-a803-7a87-858d-000000000001"
	const path = "/api/v1/projects/p1/records/r1/comments/" + id + "/reactions/heart"
	stub := &stubService{}
	srv := newTestServer(t, stub, nil, testActor(t))
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		stub.lastCommentID = ""
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Idempotency-Key", "ignored")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"reactions":[]`) ||
			stub.lastProjectID != "p1" || stub.lastRecordID != "r1" || stub.lastCommentID != id ||
			stub.lastReactionKey != "heart" || stub.lastReactionAdded != (method == http.MethodPut) {
			t.Fatalf("unexpected %s result: %d %s", method, rec.Code, rec.Body)
		}
	}
}
