package workitem

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

type stubBatchRepo struct {
	batch        workitembiz.RecordBatch
	lastProject  string
	lastHandover workitembiz.MemberHandoverInput
	calls        int
	err          error
}

func (s *stubBatchRepo) CreateRecordBatch(context.Context, workitembiz.Actor, string, workitembiz.RecordBatchInput) (workitembiz.RecordBatch, error) {
	return s.batch, s.err
}

func (s *stubBatchRepo) CreateMemberHandover(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.MemberHandoverInput) (workitembiz.RecordBatch, error) {
	s.calls++
	s.lastProject, s.lastHandover = projectID, input
	return s.batch, s.err
}

func (s *stubBatchRepo) RecordBatches(context.Context, workitembiz.Actor, string) (workitembiz.RecordBatchList, error) {
	return workitembiz.RecordBatchList{}, s.err
}

func (s *stubBatchRepo) RecordBatch(context.Context, workitembiz.Actor, string, string) (workitembiz.RecordBatch, error) {
	return s.batch, s.err
}

func (s *stubBatchRepo) RecordBatchRejections(context.Context, workitembiz.Actor, string, string) (workitembiz.RecordBatchRejectionList, error) {
	return workitembiz.RecordBatchRejectionList{}, s.err
}

func (s *stubBatchRepo) CancelRecordBatch(context.Context, workitembiz.Actor, string, string) (workitembiz.RecordBatch, error) {
	return s.batch, s.err
}

func TestMemberHandoverHandlers(t *testing.T) {
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	actor := testActor(t)
	projects := &stubProjectReader{
		handoverPreview: workitemquery.MemberHandoverPreview{
			AssigneeItems: 2,
			EligibleItems: 1,
			BlockedItems:  1,
			Rejections:    []workitembiz.RecordBatchRejection{{ID: "r1", Code: "record_frozen", Message: "已冻结"}},
			PreviewHash:   digest,
		},
	}
	batches := &stubBatchRepo{
		batch: workitembiz.RecordBatch{ID: "b1", Action: workitembiz.RecordBatchUpdate, Handover: true, Status: "queued", TotalItems: 1},
	}
	hooks := testHooks()
	hooks.ValidateObjectProperties = func(raw []byte, properties ...string) error {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		for k, v := range obj {
			if string(v) == "null" {
				return errors.New("explicit null field")
			}
			if !slices.Contains(properties, k) {
				return errors.New("unknown object property")
			}
		}
		return nil
	}
	h := NewHandler(nil, batches, nil, nil, projects, hooks)
	srv := kratoshttp.NewServer()
	r := srv.Route("/")
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/member-handovers:preview", func(ctx kratoshttp.Context) error {
		return h.PreviewMemberHandover(ctx, actor)
	})
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/member-handovers", func(ctx kratoshttp.Context) error {
		return h.CreateMemberHandover(ctx, actor)
	})

	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return rec
	}

	const previewBody = `{"memberId":"zhou","successorId":"chen","kinds":["assignee","roles"],"typeIds":["story"]}`
	const createBody = `{"memberId":"zhou","successorId":"chen","kinds":["assignee","roles"],"typeIds":["story"],"previewHash":"` + digest + `"}`

	for _, bad := range []struct {
		path string
		body string
	}{
		{"/open/v1/projects/bad%20id/member-handovers:preview", previewBody},
		{"/open/v1/projects/p1/member-handovers:preview?dryRun=true", previewBody},
		{"/open/v1/projects/p1/member-handovers?dryRun=true", createBody},
		{"/open/v1/projects/p1/member-handovers:preview", createBody},
		{"/open/v1/projects/p1/member-handovers:preview", `{"memberId":"zhou","successorId":"chen","kinds":null}`},
		{"/open/v1/projects/p1/member-handovers", `{"memberId":"zhou","successorId":"chen","extra":1}`},
	} {
		if rec := post(bad.path, bad.body); rec.Code != http.StatusBadRequest || batches.calls != 0 || projects.lastProjectID != "" {
			t.Fatalf("%s %s admitted: %d %s", bad.path, bad.body, rec.Code, rec.Body.String())
		}
	}

	rec := post("/open/v1/projects/p1/member-handovers:preview", previewBody)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
		projects.lastProjectID != "p1" || projects.lastHandoverInput.MemberID != "zhou" ||
		projects.lastHandoverInput.SuccessorID != "chen" ||
		!slices.Equal(projects.lastHandoverInput.Kinds, []string{"assignee", "roles"}) ||
		!slices.Equal(projects.lastHandoverInput.TypeIDs, []string{"story"}) ||
		!strings.Contains(rec.Body.String(), `"previewHash":"`+digest+`"`) {
		t.Fatalf("preview got %d %s input=%+v", rec.Code, rec.Body.String(), projects.lastHandoverInput)
	}

	rec = post("/open/v1/projects/p1/member-handovers", createBody)
	if rec.Code != http.StatusAccepted || rec.Header().Get("Cache-Control") != "no-store" ||
		batches.lastProject != "p1" || batches.lastHandover.PreviewHash != digest ||
		!strings.Contains(rec.Body.String(), `"handover":true`) {
		t.Fatalf("create got %d %s input=%+v", rec.Code, rec.Body.String(), batches.lastHandover)
	}

	projects.err = errs.Forbidden("project_admin_required", "需要项目管理员权限")
	if rec := post("/open/v1/projects/p1/member-handovers:preview", previewBody); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), `"code":"project_admin_required"`) {
		t.Fatalf("preview error got %d %s", rec.Code, rec.Body.String())
	}

	batches.err = errs.Conflict("invalid_handover_preview", "交接范围或工作项已变化，请重新预览")
	if rec := post("/open/v1/projects/p1/member-handovers", createBody); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `"code":"invalid_handover_preview"`) {
		t.Fatalf("create error got %d %s", rec.Code, rec.Body.String())
	}

	unconfigured := NewHandler(nil, nil, nil, nil, nil, hooks)
	srvUnconfigured := kratoshttp.NewServer()
	srvUnconfigured.Route("/").Handle(http.MethodPost, "/open/v1/projects/{projectId}/member-handovers:preview", func(ctx kratoshttp.Context) error {
		return unconfigured.PreviewMemberHandover(ctx, actor)
	})
	srvUnconfigured.Route("/").Handle(http.MethodPost, "/open/v1/projects/{projectId}/member-handovers", func(ctx kratoshttp.Context) error {
		return unconfigured.CreateMemberHandover(ctx, actor)
	})
	for _, target := range []struct {
		path string
		body string
	}{
		{"/open/v1/projects/p1/member-handovers:preview", previewBody},
		{"/open/v1/projects/p1/member-handovers", createBody},
	} {
		rec := httptest.NewRecorder()
		srvUnconfigured.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, target.path, strings.NewReader(target.body)))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("unconfigured %s got %d %s", target.path, rec.Code, rec.Body.String())
		}
	}
}
