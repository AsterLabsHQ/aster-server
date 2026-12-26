package workitem

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestUpdateRecordFieldGroupHandler(t *testing.T) {
	actor := testActor(t)
	const recID = "01961409-0ed9-720a-902a-100000000001"
	rev := workitembiz.WorkItemRevision(strings.Repeat("c", 64))

	stub := &stubService{
		record: workitembiz.Record{ID: recID, WorkItemRevision: rev},
	}
	h := NewHandler(stub, nil, nil, nil, testObjectMemberHooks())
	srv := kratoshttp.NewServer()
	r := srv.Route("/")
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:update-field-group", func(ctx kratoshttp.Context) error {
		return h.UpdateRecordFieldGroup(ctx, actor)
	})

	for _, body := range []string{
		`{"fieldId":"bids","action":"append","group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"replace","index":0,"expected":{"vendor":"A","note":null},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"remove","index":0,"expected":{"vendor":"B"}}`,
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":update-field-group", strings.NewReader(body)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) {
			t.Fatalf("valid update-field-group %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}
	for _, body := range []string{
		`{"fieldId":"bids","action":"append","index":0,"group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"append","expected":{"vendor":"A"},"group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"replace","expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"replace","index":-1,"expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"remove","index":0,"expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"other","group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"append","group":{"vendor":"A"},"extra":1}`,
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":update-field-group", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid update-field-group %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}
}
