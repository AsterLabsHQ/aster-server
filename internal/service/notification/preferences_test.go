package notification

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
)

type stubPreferencesRepo struct {
	notificationbiz.Repo
	prefs     notificationbiz.MemberNotificationPreferences
	lastActor authz.Subject
	lastInput notificationbiz.UpdateMemberNotificationPreferencesInput
	getCalls  int
	putCalls  int
	err       error
}

func (s *stubPreferencesRepo) MemberNotificationPreferences(_ context.Context, actor authz.Subject) (notificationbiz.MemberNotificationPreferences, error) {
	s.lastActor = actor
	s.getCalls++
	return s.prefs, s.err
}

func (s *stubPreferencesRepo) UpdateMemberNotificationPreferences(_ context.Context, actor authz.Subject,
	input notificationbiz.UpdateMemberNotificationPreferencesInput,
) (notificationbiz.MemberNotificationPreferences, error) {
	s.lastActor, s.lastInput = actor, input
	s.putCalls++
	return s.prefs, s.err
}

func newPreferencesTestHandler(repo notificationbiz.Repo) (*kratoshttp.Server, authz.Subject) {
	subject, err := authz.NewMemberSubject("demo", "chen")
	if err != nil {
		panic(err)
	}
	writeError := func(ctx kratoshttp.Context, status int, code, message string) error {
		return ctx.JSON(status, map[string]string{"code": code, "message": message})
	}
	hooks := Hooks{
		ValidateObjectProperties: func(raw []byte, allowed ...string) error {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(raw, &obj); err != nil {
				return err
			}
			for key := range obj {
				if !slices.Contains(allowed, key) {
					return errors.New("unknown property: " + key)
				}
			}
			return nil
		},
		ReadJSON: func(ctx kratoshttp.Context, target any, validate func([]byte) error) bool {
			raw, err := io.ReadAll(ctx.Request().Body)
			if err != nil {
				_ = writeError(ctx, http.StatusBadRequest, "invalid_json", err.Error())
				return false
			}
			if validate != nil {
				if err := validate(raw); err != nil {
					_ = writeError(ctx, http.StatusBadRequest, "invalid_json", err.Error())
					return false
				}
			}
			if err := json.Unmarshal(raw, target); err != nil {
				_ = writeError(ctx, http.StatusBadRequest, "invalid_json", err.Error())
				return false
			}
			return true
		},
		WriteError: writeError,
		HandleError: func(ctx kratoshttp.Context, _ string, err error) error {
			if problem, ok := errs.As(err); ok {
				return writeError(ctx, problem.Status, problem.Code, problem.Message)
			}
			return writeError(ctx, http.StatusInternalServerError, "internal_error", err.Error())
		},
	}
	h := NewHandler(repo, hooks)
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	root.Handle(http.MethodGet, "/preferences", func(ctx kratoshttp.Context) error {
		return h.memberNotificationPreferences(ctx, subject, "req-1")
	})
	root.Handle(http.MethodPut, "/preferences", func(ctx kratoshttp.Context) error {
		return h.updateMemberNotificationPreferences(ctx, subject, "req-2")
	})
	return srv, subject
}

func TestMemberNotificationPreferencesHandlers(t *testing.T) {
	defaults := notificationbiz.MemberNotificationPreferences{
		Revision:        0,
		Categories:      notificationbiz.DefaultNotificationCategories(),
		MutedProjectIDs: nil,
	}
	repo := &stubPreferencesRepo{prefs: defaults}
	srv, subject := newPreferencesTestHandler(repo)

	req := httptest.NewRequest(http.MethodGet, "/preferences", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || repo.getCalls != 1 || repo.lastActor != subject {
		t.Fatalf("GET preferences failed: status=%d calls=%d body=%s", rec.Code, repo.getCalls, rec.Body.String())
	}
	var got notificationbiz.MemberNotificationPreferences
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Revision != 0 || !got.Categories.Assigned || !got.Categories.Mention || got.MutedProjectIDs == nil || len(got.MutedProjectIDs) != 0 {
		t.Fatalf("unexpected default preferences response: %+v", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/preferences?extra=1", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_query") {
		t.Fatalf("GET with query was not rejected: status=%d body=%s", rec.Code, rec.Body.String())
	}

	updated := notificationbiz.MemberNotificationPreferences{
		Revision:        1,
		Categories:      notificationbiz.DefaultNotificationCategories(),
		MutedProjectIDs: []string{"proj-a"},
	}
	updated.Categories.Assigned = false
	repo.prefs = updated
	validBody := `{"expectedRevision":0,"categories":{"assigned":false,"node":true,"due":true,"mention":true,"followed":true,"automation":true,"reviewIssue":true,"metricDigest":true,"recordImport":true,"spaceAccess":true,"agent":true},"mutedProjectIds":["proj-a"]}`
	req = httptest.NewRequest(http.MethodPut, "/preferences", strings.NewReader(validBody))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || repo.putCalls != 1 || repo.lastInput.ExpectedRevision != 0 || repo.lastInput.Categories.Assigned {
		t.Fatalf("PUT preferences failed: status=%d calls=%d input=%+v body=%s", rec.Code, repo.putCalls, repo.lastInput, rec.Body.String())
	}

	for _, tc := range []struct {
		name string
		body string
		code string
	}{
		{"missing category", `{"expectedRevision":1,"categories":{"assigned":true},"mutedProjectIds":[]}`, "invalid_json"},
		{"unknown field", `{"expectedRevision":1,"categories":{"assigned":true,"node":true,"due":true,"mention":true,"followed":true,"automation":true,"reviewIssue":true,"metricDigest":true,"recordImport":true,"spaceAccess":true,"agent":true},"mutedProjectIds":[],"extra":1}`, "invalid_json"},
		{"null muted list", `{"expectedRevision":1,"categories":{"assigned":true,"node":true,"due":true,"mention":true,"followed":true,"automation":true,"reviewIssue":true,"metricDigest":true,"recordImport":true,"spaceAccess":true,"agent":true},"mutedProjectIds":null}`, "invalid_json"},
		{"negative revision", `{"expectedRevision":-1,"categories":{"assigned":true,"node":true,"due":true,"mention":true,"followed":true,"automation":true,"reviewIssue":true,"metricDigest":true,"recordImport":true,"spaceAccess":true,"agent":true},"mutedProjectIds":[]}`, "invalid_revision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/preferences", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("%s: status=%d body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}

	repo.err = errs.Conflict("stale_notification_preferences_revision", "通知偏好已更新，请刷新后重试")
	req = httptest.NewRequest(http.MethodPut, "/preferences", strings.NewReader(validBody))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "stale_notification_preferences_revision") {
		t.Fatalf("revision conflict not mapped to 409: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
