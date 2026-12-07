package workitem

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/authz"
	domain "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

type stubService struct {
	commentsPage domain.RecordCommentPage
	comment      domain.RecordComment
	followers    domain.RecordFollowerPage
	followed     domain.FollowedRecordPage
	attachment   domain.WorkItemAttachment
	attachmentB  []byte
	bindings     domain.ProjectRoleDefaultBindings
	err          error

	lastProjectID    string
	lastRecordID     string
	lastCommentID    string
	lastMemberID     string
	lastFollowing    bool
	lastIdempotency  string
	lastDeleteRev    int64
	lastUploadName   string
	lastUploadBytes  []byte
	lastDownloadID   string
	lastReplaceInput domain.ReplaceProjectRoleDefaultBindingsInput
}

func (s *stubService) RecordComments(_ context.Context, _ domain.Actor, projectID, recordID string, _ domain.RecordPageQuery) (domain.RecordCommentPage, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.commentsPage, s.err
}

func (s *stubService) RecordComment(_ context.Context, _ domain.Actor, projectID, recordID, commentID string) (domain.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastCommentID = projectID, recordID, commentID
	return s.comment, s.err
}

func (s *stubService) CreateRecordComment(_ context.Context, _ domain.Actor, projectID, recordID string, input domain.CreateRecordCommentInput, key string) (domain.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastIdempotency = projectID, recordID, key
	out := s.comment
	if out.Body == "" {
		out.Body = input.Body
	}
	return out, s.err
}

func (s *stubService) UpdateRecordComment(_ context.Context, _ domain.Actor, projectID, recordID, commentID string, input domain.UpdateRecordCommentInput) (domain.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastCommentID = projectID, recordID, commentID
	out := s.comment
	if out.Body == "" {
		out.Body = input.Body
	}
	return out, s.err
}

func (s *stubService) DeleteRecordComment(_ context.Context, _ domain.Actor, projectID, recordID, commentID string, revision int64) error {
	s.lastProjectID, s.lastRecordID, s.lastCommentID, s.lastDeleteRev = projectID, recordID, commentID, revision
	return s.err
}

func (s *stubService) RecordFollowers(_ context.Context, _ domain.Actor, projectID, recordID string, _ domain.RecordPageQuery) (domain.RecordFollowerPage, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.followers, s.err
}

func (s *stubService) SetRecordFollower(_ context.Context, _ domain.Actor, projectID, recordID, memberID string, following bool) error {
	s.lastProjectID, s.lastRecordID, s.lastMemberID, s.lastFollowing = projectID, recordID, memberID, following
	return s.err
}

func (s *stubService) FollowedRecords(_ context.Context, _ domain.Actor, _ domain.FollowedRecordQuery) (domain.FollowedRecordPage, error) {
	return s.followed, s.err
}

func (s *stubService) UploadWorkItemAttachment(_ context.Context, _ domain.Actor, projectID, fileName string, content []byte) (domain.WorkItemAttachment, error) {
	s.lastProjectID, s.lastUploadName, s.lastUploadBytes = projectID, fileName, content
	return s.attachment, s.err
}

func (s *stubService) DownloadWorkItemAttachment(_ context.Context, _ domain.Actor, projectID, recordID, attachmentID string) (domain.WorkItemAttachment, []byte, error) {
	s.lastProjectID, s.lastRecordID, s.lastDownloadID = projectID, recordID, attachmentID
	return s.attachment, s.attachmentB, s.err
}

func (s *stubService) ProjectRoleDefaultBindings(_ context.Context, _ domain.Actor, projectID string) (domain.ProjectRoleDefaultBindings, error) {
	s.lastProjectID = projectID
	return s.bindings, s.err
}

func (s *stubService) ReplaceProjectRoleDefaultBindings(_ context.Context, _ domain.Actor, projectID string, input domain.ReplaceProjectRoleDefaultBindingsInput) (domain.ProjectRoleDefaultBindings, error) {
	s.lastProjectID, s.lastReplaceInput = projectID, input
	return s.bindings, s.err
}

func testHooks() Hooks {
	writeErr := func(ctx kratoshttp.Context, status int, code, message string) error {
		return ctx.JSON(status, map[string]string{"code": code, "message": message})
	}
	return Hooks{
		ConfigJSONBodyLimit: 1 << 20,
		ReadJSON: func(ctx kratoshttp.Context, limit int64, validate func([]byte) error, target any) bool {
			raw, err := io.ReadAll(io.LimitReader(ctx.Request().Body, limit+1))
			if err != nil {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", "read failed")
				return false
			}
			if validate != nil {
				if err := validate(raw); err != nil {
					_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", err.Error())
					return false
				}
			}
			if err := json.Unmarshal(raw, target); err != nil {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", err.Error())
				return false
			}
			return true
		},
		ValidateObjectMembers: func(_ []byte, _ bool, _ func(string, json.RawMessage) error, _ ...string) error {
			return nil
		},
		ValidateObjectProperties: func(_ []byte, _ ...string) error { return nil },
		ValidIdentifier:          func(s string) bool { return s != "" && !strings.Contains(s, " ") },
		ValidIdentifiers: func(ids []string) bool {
			for _, id := range ids {
				if id == "" || strings.Contains(id, " ") {
					return false
				}
			}
			return true
		},
		LimitRequestBody: func(ctx kratoshttp.Context, maxBytes int64) io.ReadCloser {
			return http.MaxBytesReader(ctx.Response(), ctx.Request().Body, maxBytes)
		},
		RequestHasBody: func(r *http.Request) bool {
			return r.ContentLength > 0
		},
		ReadIdempotencyKey: func(ctx kratoshttp.Context) (string, bool) {
			return ctx.Request().Header.Get("Idempotency-Key"), true
		},
		ReadRecordPage: func(_ kratoshttp.Context) (domain.RecordPageQuery, bool) {
			return domain.RecordPageQuery{}, true
		},
		ReadRecordPageValues: func(_ kratoshttp.Context, values url.Values, _ int) (domain.RecordPageQuery, bool) {
			return domain.RecordPageQuery{Cursor: values.Get("cursor")}, true
		},
		WriteError: writeErr,
		HandleError: func(ctx kratoshttp.Context, _ string, err error) error {
			var domainErr *errs.Error
			if errors.As(err, &domainErr) {
				return writeErr(ctx, domainErr.Status, domainErr.Code, domainErr.Message)
			}
			return writeErr(ctx, http.StatusInternalServerError, "internal_error", err.Error())
		},
	}
}

func testActor(t *testing.T) domain.Actor {
	t.Helper()
	subject, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	return domain.Actor{Subject: subject, RequestID: "req-1"}
}

func newTestServer(t *testing.T, svc Service, actor domain.Actor) *kratoshttp.Server {
	t.Helper()
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	h := NewHandler(svc, testHooks())
	bind := func(method, path string, fn func(kratoshttp.Context, domain.Actor) error) {
		root.Handle(method, path, func(ctx kratoshttp.Context) error {
			return fn(ctx, actor)
		})
	}
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/comments", h.RecordComments)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/records/{recordId}/comments", h.CreateRecordComment)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", h.RecordComment)
	bind(http.MethodPatch, "/api/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", h.UpdateRecordComment)
	bind(http.MethodDelete, "/api/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", h.DeleteRecordComment)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/followers", h.RecordFollowers)
	bind(http.MethodPut, "/api/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", h.FollowRecord)
	bind(http.MethodDelete, "/api/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", h.UnfollowRecord)
	bind(http.MethodGet, "/api/v1/me/followed-records", h.FollowedRecords)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/attachments", h.UploadWorkItemAttachment)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/attachments/{attachmentId}", h.DownloadWorkItemAttachment)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/role-default-bindings", h.ProjectRoleDefaultBindings)
	bind(http.MethodPut, "/api/v1/projects/{projectId}/role-default-bindings", h.ReplaceProjectRoleDefaultBindings)
	return srv
}

func TestWorkItemHandlerRoutesAndValidation(t *testing.T) {
	actor := testActor(t)
	stub := &stubService{
		comment:     domain.RecordComment{ID: "019b76da-a803-7a87-858d-000000000001", Body: "ok", Revision: 1},
		attachment:  domain.WorkItemAttachment{ID: "att-1", FileName: "spec.txt", SizeBytes: 4},
		attachmentB: []byte("data"),
		bindings:    domain.ProjectRoleDefaultBindings{Revision: 1, Keys: []string{"qa"}, Bindings: []domain.ProjectRoleDefaultBinding{}},
	}
	srv := newTestServer(t, stub, actor)

	t.Run("create comment trims body and passes idempotency key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/r1/comments", strings.NewReader(`{"body":"  hello  "}`))
		req.Header.Set("Idempotency-Key", "idem-1")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated || stub.lastProjectID != "p1" || stub.lastRecordID != "r1" || stub.lastIdempotency != "idem-1" {
			t.Fatalf("unexpected response %d body=%s stub=%+v", rec.Code, rec.Body.String(), stub)
		}
	})

	t.Run("follow me resolves actor member id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/records/r1/followers/me", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent || stub.lastMemberID != actor.MemberID() || !stub.lastFollowing {
			t.Fatalf("unexpected follow response %d member=%q following=%v", rec.Code, stub.lastMemberID, stub.lastFollowing)
		}
	})

	t.Run("download attachment sets content-disposition and nosniff", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/records/r1/attachments/att-1", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
			!strings.Contains(rec.Header().Get("Content-Disposition"), "spec.txt") || !bytes.Equal(rec.Body.Bytes(), []byte("data")) {
			t.Fatalf("unexpected download response %d headers=%v body=%q", rec.Code, rec.Header(), rec.Body.String())
		}
	})

	t.Run("upload attachment rejects unsupported media type", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/attachments?fileName=a.txt", strings.NewReader("abc"))
		req.Header.Set("Content-Type", "text/plain")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("expected 415, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("nil service still returns 400 on malformed JSON before 500", func(t *testing.T) {
		nilSrv := newTestServer(t, nil, actor)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/r1/comments", strings.NewReader("{bad"))
		rec := httptest.NewRecorder()
		nilSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on malformed JSON with nil service, got %d body=%s", rec.Code, rec.Body.String())
		}
		validReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/role-default-bindings", nil)
		validRec := httptest.NewRecorder()
		nilSrv.ServeHTTP(validRec, validReq)
		if validRec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500 on valid request with nil service, got %d", validRec.Code)
		}
	})

	t.Run("role default bindings validates expectedRevision", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/role-default-bindings", strings.NewReader(`{"bindings":[]}`))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 missing expectedRevision, got %d body=%s", rec.Code, rec.Body.String())
		}
		req2 := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/role-default-bindings",
			strings.NewReader(`{"expectedRevision":0,"bindings":[{"key":"qa","memberIds":["member-a"]}]}`))
		rec2 := httptest.NewRecorder()
		srv.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK || len(stub.lastReplaceInput.Bindings) != 1 || stub.lastReplaceInput.Bindings[0].Key != "qa" {
			t.Fatalf("expected 200 replace bindings, got %d body=%s input=%+v", rec2.Code, rec2.Body.String(), stub.lastReplaceInput)
		}
	})

	t.Run("comment mention self-mention rejected at HTTP layer", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/r1/comments",
			strings.NewReader(`{"body":"hi","mentionMemberIds":["member-a"]}`))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_record_comment_mentions") {
			t.Fatalf("expected 400 invalid_record_comment_mentions, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	_ = workitemkit.MaxRecordCommentBodyBytes
}
