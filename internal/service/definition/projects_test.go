package definition

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

type stubService struct {
	definitionbiz.Repo
	actor        definitionbiz.Actor
	projectID    string
	spaceID      string
	memberID     string
	eventID      string
	role         string
	revision     int64
	pageQuery    definitionbiz.RecordPageQuery
	auditQuery   definitionbiz.ProjectConfigurationAuditQuery
	previewInput definitionbiz.ProjectPermissionPreviewInput

	projects             []definitionbiz.Project
	projectSettings      definitionbiz.ProjectSettings
	projectSettingsInput definitionbiz.UpdateProjectSettingsInput
	lifecycle            definitionbiz.ProjectRecycleBinEntry
	binPage              definitionbiz.ProjectRecycleBinPage
	members              []definitionbiz.ProjectMember
	candidates           []definitionbiz.Member
	groups               []identitymodel.TenantPermissionGroupSummary
	preview              definitionbiz.ProjectPermissionPreview
	auditPage            definitionbiz.ProjectConfigurationAuditPage
	auditEvt             definitionbiz.ProjectConfigurationAuditDetail
	spacePage            definitionbiz.SpaceAuditPage
	err                  error
}

func (s *stubService) Projects(_ context.Context, actor definitionbiz.Actor) ([]definitionbiz.Project, error) {
	s.actor = actor
	return s.projects, s.err
}

func (s *stubService) ProjectSettings(_ context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectSettings, error) {
	s.actor, s.projectID = actor, projectID
	return s.projectSettings, s.err
}

func (s *stubService) UpdateProjectSettings(_ context.Context, actor definitionbiz.Actor, projectID string, input definitionbiz.UpdateProjectSettingsInput) (definitionbiz.ProjectSettings, error) {
	s.actor, s.projectID, s.projectSettingsInput = actor, projectID, input
	return s.projectSettings, s.err
}

func (s *stubService) ProjectLifecycle(_ context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectRecycleBinEntry, error) {
	s.actor, s.projectID = actor, projectID
	return s.lifecycle, s.err
}

func (s *stubService) ProjectRecycleBin(_ context.Context, actor definitionbiz.Actor, input definitionbiz.RecordPageQuery) (definitionbiz.ProjectRecycleBinPage, error) {
	s.actor, s.pageQuery = actor, input
	return s.binPage, s.err
}

func (s *stubService) DeleteProject(_ context.Context, actor definitionbiz.Actor, projectID string, revision int64) (definitionbiz.ProjectRecycleBinEntry, error) {
	s.actor, s.projectID, s.revision = actor, projectID, revision
	return s.lifecycle, s.err
}

func (s *stubService) RestoreProjectFromRecycleBin(_ context.Context, actor definitionbiz.Actor, projectID string, revision int64) (definitionbiz.ProjectRecycleBinEntry, error) {
	s.actor, s.projectID, s.revision = actor, projectID, revision
	return s.lifecycle, s.err
}

func (s *stubService) ProjectMembers(_ context.Context, actor definitionbiz.Actor, projectID string) ([]definitionbiz.ProjectMember, error) {
	s.actor, s.projectID = actor, projectID
	return s.members, s.err
}

func (s *stubService) MemberCandidates(_ context.Context, actor definitionbiz.Actor, projectID string) ([]definitionbiz.Member, error) {
	s.actor, s.projectID = actor, projectID
	return s.candidates, s.err
}

func (s *stubService) SetProjectMember(_ context.Context, actor definitionbiz.Actor, projectID, memberID, role string) (definitionbiz.ProjectMember, error) {
	s.actor, s.projectID, s.memberID, s.role = actor, projectID, memberID, role
	return definitionbiz.ProjectMember{ID: memberID, Role: role}, s.err
}

func (s *stubService) RemoveProjectMember(_ context.Context, actor definitionbiz.Actor, projectID, memberID string) error {
	s.actor, s.projectID, s.memberID = actor, projectID, memberID
	return s.err
}

func (s *stubService) PreviewProjectPermissions(_ context.Context, actor definitionbiz.Actor, projectID string, input definitionbiz.ProjectPermissionPreviewInput) (definitionbiz.ProjectPermissionPreview, error) {
	s.actor, s.projectID, s.previewInput = actor, projectID, input
	return s.preview, s.err
}

func (s *stubService) ProjectPermissionGroups(_ context.Context, actor definitionbiz.Actor, projectID string) ([]identitymodel.TenantPermissionGroupSummary, error) {
	s.actor, s.projectID = actor, projectID
	return s.groups, s.err
}

func (s *stubService) ProjectConfigurationAudit(_ context.Context, actor definitionbiz.Actor, projectID string, query definitionbiz.ProjectConfigurationAuditQuery) (definitionbiz.ProjectConfigurationAuditPage, error) {
	s.actor, s.projectID, s.auditQuery = actor, projectID, query
	return s.auditPage, s.err
}

func (s *stubService) ProjectConfigurationAuditEvent(_ context.Context, actor definitionbiz.Actor, projectID, eventID string) (definitionbiz.ProjectConfigurationAuditDetail, error) {
	s.actor, s.projectID, s.eventID = actor, projectID, eventID
	return s.auditEvt, s.err
}

func (s *stubService) SpaceAudit(_ context.Context, actor definitionbiz.Actor, spaceID string, query definitionbiz.SpaceAuditQuery) (definitionbiz.SpaceAuditPage, error) {
	s.actor, s.spaceID, s.auditQuery = actor, spaceID, query
	return s.spacePage, s.err
}

var testIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func testActor(t *testing.T) definitionbiz.Actor {
	t.Helper()
	subject, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	return definitionbiz.Actor{Subject: subject, RequestID: "req-test"}
}

func newTestHandler(svc definitionbiz.Repo) *Handler {
	writeErr := func(ctx kratoshttp.Context, status int, code, message string) error {
		return ctx.JSON(status, httperr.ResponseBody{Code: code, Message: message})
	}
	return NewHandler(svc, Hooks{
		JSONBodyLimit: 1 << 20,
		ReadJSON: func(ctx kratoshttp.Context, _ int64, validate func([]byte) error, dst any) bool {
			raw, err := io.ReadAll(ctx.Request().Body)
			if err != nil {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", err.Error())
				return false
			}
			if validate != nil {
				if err := validate(raw); err != nil {
					_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", err.Error())
					return false
				}
			}
			if err := json.Unmarshal(raw, dst); err != nil {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", err.Error())
				return false
			}
			return true
		},
		ValidateObject: func([]byte) error { return nil },
		ValidateObjectMembers: func(raw []byte, foldNames bool, visit func(string, json.RawMessage) error, nullableFields ...string) error {
			decoder := json.NewDecoder(bytes.NewReader(raw))
			start, err := decoder.Token()
			if err != nil || start != json.Delim('{') {
				return errors.New("expected an object")
			}
			names := make(map[string]struct{})
			for decoder.More() {
				token, err := decoder.Token()
				if err != nil {
					return err
				}
				field, ok := token.(string)
				if !ok {
					return errors.New("expected an object field")
				}
				name := field
				if foldNames {
					name = strings.ToLower(field)
				}
				if _, seen := names[name]; seen {
					return errors.New("duplicate object field")
				}
				names[name] = struct{}{}
				var value json.RawMessage
				if err := decoder.Decode(&value); err != nil {
					return err
				}
				if bytes.Equal(value, []byte("null")) && !slices.Contains(nullableFields, name) {
					return errors.New("explicit null field")
				}
				if visit != nil {
					if err := visit(name, value); err != nil {
						return err
					}
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim('}') {
				return errors.New("expected end of object")
			}
			return nil
		},
		ValidateObjectProperties: func([]byte, ...string) error {
			return nil
		},
		ValidIdentifier: testIdentifierPattern.MatchString,
		ReadRecordPageValues: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (definitionbiz.RecordPageQuery, bool) {
			query := definitionbiz.RecordPageQuery{Limit: 50, Cursor: values.Get("cursor")}
			if len(query.Cursor) > cursorLimit {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_cursor", "cursor too long")
				return definitionbiz.RecordPageQuery{}, false
			}
			if values.Has("limit") {
				limit, err := strconv.Atoi(values.Get("limit"))
				if err != nil || limit < 1 || limit > 100 {
					_ = writeErr(ctx, http.StatusBadRequest, "invalid_limit", "limit out of range")
					return definitionbiz.RecordPageQuery{}, false
				}
				query.Limit = limit
			}
			return query, true
		},
		ReadRecycleBinPage: func(ctx kratoshttp.Context) (definitionbiz.RecordPageQuery, bool) {
			return definitionbiz.RecordPageQuery{Limit: 20, Cursor: ctx.Request().URL.Query().Get("cursor")}, true
		},
		ReadLifecycleDeleteRevision: func(ctx kratoshttp.Context, _ string) (int64, bool) {
			rev, err := strconv.ParseInt(ctx.Request().URL.Query().Get("revision"), 10, 64)
			if err != nil || rev < 1 {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_revision", "bad revision")
				return 0, false
			}
			return rev, true
		},
		ReadRecycleBinRestoreRevision: func(ctx kratoshttp.Context, _ string) (int64, bool) {
			var body struct {
				Revision int64 `json:"revision"`
			}
			if err := json.NewDecoder(ctx.Request().Body).Decode(&body); err != nil || body.Revision < 1 {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_revision", "bad restore revision")
				return 0, false
			}
			return body.Revision, true
		},
		WriteError: writeErr,
		HandleError: func(ctx kratoshttp.Context, _ string, err error) error {
			mapped := httperr.MapHTTP(err)
			return writeErr(ctx, mapped.Status, mapped.Code, mapped.Message)
		},
	})
}

func TestDefinitionProjectGovernanceHandlers(t *testing.T) {
	actor := testActor(t)
	svc := &stubService{
		lifecycle: definitionbiz.ProjectRecycleBinEntry{ID: "proj-1", Name: "Alpha", SpaceID: "space-1", Revision: 2},
		preview:   definitionbiz.ProjectPermissionPreview{ConfigRevision: 4, MemberID: "m-2", TypeID: "task"},
		auditEvt:  definitionbiz.ProjectConfigurationAuditDetail{ProjectConfigurationAuditEntry: definitionbiz.ProjectConfigurationAuditEntry{ID: "evt-1", Type: "project.deleted"}, Details: map[string]any{"lifecycleRevision": int64(2)}},
	}
	handler := newTestHandler(svc)
	server := kratoshttp.NewServer()
	root := server.Route("/")
	bind := func(method, path string, fn func(kratoshttp.Context, definitionbiz.Actor) error) {
		root.Handle(method, path, func(ctx kratoshttp.Context) error { return fn(ctx, actor) })
	}
	bind(http.MethodGet, "/open/v1/projects", handler.Projects)
	bind(http.MethodGet, "/open/v1/projects/recycle-bin", handler.ProjectRecycleBin)
	bind(http.MethodGet, "/open/v1/projects/{projectId}/lifecycle", handler.ProjectLifecycle)
	bind(http.MethodDelete, "/open/v1/projects/{projectId}", handler.DeleteProject)
	bind(http.MethodPost, "/open/v1/projects/recycle-bin/{projectId}:restore", handler.RestoreProjectFromRecycleBin)
	bind(http.MethodGet, "/open/v1/projects/{projectId}/members", handler.ProjectMembers)
	bind(http.MethodGet, "/open/v1/projects/{projectId}/member-candidates", handler.MemberCandidates)
	bind(http.MethodPut, "/open/v1/projects/{projectId}/members/{memberId}", handler.SetProjectMember)
	bind(http.MethodDelete, "/open/v1/projects/{projectId}/members/{memberId}", handler.RemoveProjectMember)
	bind(http.MethodPost, "/open/v1/projects/{projectId}/permissions:preview", handler.PreviewProjectPermissions)
	bind(http.MethodGet, "/open/v1/projects/{projectId}/permission-groups", handler.ProjectPermissionGroups)
	bind(http.MethodGet, "/open/v1/projects/{projectId}/configuration-audit", handler.ProjectConfigurationAudit)
	bind(http.MethodGet, "/open/v1/projects/{projectId}/configuration-audit/{eventId}", handler.ProjectConfigurationAuditEvent)
	bind(http.MethodGet, "/open/v1/spaces/{spaceId}/audit", handler.SpaceAudit)

	do := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}

	if res := do(http.MethodGet, "/open/v1/projects", ""); res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("Projects empty slice mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodGet, "/open/v1/projects/recycle-bin?cursor=c1", ""); res.Code != http.StatusOK || svc.pageQuery.Cursor != "c1" || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("ProjectRecycleBin mismatch: %d %s %+v", res.Code, res.Body, svc.pageQuery)
	}
	if res := do(http.MethodGet, "/open/v1/projects/proj-1/lifecycle", ""); res.Code != http.StatusOK || svc.projectID != "proj-1" {
		t.Fatalf("ProjectLifecycle mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodDelete, "/open/v1/projects/proj-1?revision=2", ""); res.Code != http.StatusOK || svc.revision != 2 {
		t.Fatalf("DeleteProject mismatch: %d %s rev=%d", res.Code, res.Body, svc.revision)
	}
	if res := do(http.MethodPost, "/open/v1/projects/recycle-bin/proj-1:restore", `{"revision":3}`); res.Code != http.StatusOK || svc.revision != 3 {
		t.Fatalf("RestoreProjectFromRecycleBin mismatch: %d %s rev=%d", res.Code, res.Body, svc.revision)
	}
	if res := do(http.MethodGet, "/open/v1/projects/proj-1/members", ""); res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("ProjectMembers mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodGet, "/open/v1/projects/proj-1/member-candidates", ""); res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("MemberCandidates mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodPut, "/open/v1/projects/proj-1/members/m-2", `{"role":"owner"}`); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_project_role"`) {
		t.Fatalf("SetProjectMember invalid role mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodPut, "/open/v1/projects/proj-1/members/m-2", `{"role":"editor"}`); res.Code != http.StatusOK || svc.memberID != "m-2" || svc.role != "editor" {
		t.Fatalf("SetProjectMember mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodDelete, "/open/v1/projects/proj-1/members/m-2", ""); res.Code != http.StatusNoContent || svc.memberID != "m-2" {
		t.Fatalf("RemoveProjectMember mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodPost, "/open/v1/projects/proj-1/permissions:preview", `{"memberId":"m-2","typeId":"task"}`); res.Code != http.StatusOK || svc.previewInput.MemberID != "m-2" || svc.previewInput.TypeID != "task" {
		t.Fatalf("PreviewProjectPermissions mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodGet, "/open/v1/projects/proj-1/permission-groups", ""); res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("ProjectPermissionGroups mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodGet, "/open/v1/projects/proj-1/configuration-audit?eventType=bad/type", ""); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_project_configuration_audit_filter"`) {
		t.Fatalf("ProjectConfigurationAudit filter scope mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodGet, "/open/v1/spaces/space-1/audit?eventType=bad/type", ""); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_space_audit_filter"`) {
		t.Fatalf("SpaceAudit shared query parser scope mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodGet, "/open/v1/projects/proj-1/configuration-audit?limit=10&eventType=project.deleted", ""); res.Code != http.StatusOK || svc.auditQuery.Limit != 10 || svc.auditQuery.EventType != "project.deleted" {
		t.Fatalf("ProjectConfigurationAudit mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodGet, "/open/v1/projects/proj-1/configuration-audit/evt-1?extra=1", ""); res.Code != http.StatusBadRequest {
		t.Fatalf("ProjectConfigurationAuditEvent query guard mismatch: %d %s", res.Code, res.Body)
	}
	if res := do(http.MethodGet, "/open/v1/projects/proj-1/configuration-audit/evt-1", ""); res.Code != http.StatusOK || svc.eventID != "evt-1" {
		t.Fatalf("ProjectConfigurationAuditEvent mismatch: %d %s", res.Code, res.Body)
	}
}

func TestDefinitionProjectSettingsHandlers(t *testing.T) {
	actor := testActor(t)
	svc := &stubService{
		projectSettings: definitionbiz.ProjectSettings{ProjectID: "proj-1", Name: "Alpha"},
	}
	handler := newTestHandler(svc)
	server := kratoshttp.NewServer()
	root := server.Route("/")
	bind := func(method, path string, fn func(kratoshttp.Context, definitionbiz.Actor) error) {
		root.Handle(method, path, func(ctx kratoshttp.Context) error { return fn(ctx, actor) })
	}
	bind(http.MethodGet, "/open/v1/projects/{projectId}/settings", handler.ProjectSettings)
	bind(http.MethodPut, "/open/v1/projects/{projectId}/settings", handler.UpdateProjectSettings)

	do := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}

	if res := do(http.MethodGet, "/open/v1/projects/proj-1/settings", ""); res.Code != http.StatusOK ||
		svc.projectID != "proj-1" || !strings.Contains(res.Body.String(), `"projectId":"proj-1"`) ||
		!strings.Contains(res.Body.String(), `"name":"Alpha"`) {
		t.Fatalf("ProjectSettings mismatch: %d %s", res.Code, res.Body)
	}

	svc.projectID = ""
	for _, body := range []string{
		`{"name":"Beta"}`,
		`{"expectedName":"Alpha"}`,
		`{"name":"Beta","expectedName":null}`,
		`{"name":"Beta","expectedName":"Alpha","extra":1}`,
		`{"name":"Beta","name":"Gamma","expectedName":"Alpha"}`,
	} {
		res := do(http.MethodPut, "/open/v1/projects/proj-1/settings", body)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_json"`) || svc.projectID != "" {
			t.Fatalf("invalid project settings body %s reached service or returned wrong error: %d %s", body, res.Code, res.Body)
		}
	}

	svc.projectSettings = definitionbiz.ProjectSettings{ProjectID: "proj-1", Name: "Beta"}
	res := do(http.MethodPut, "/open/v1/projects/proj-1/settings", `{"name":"Beta","expectedName":"Alpha"}`)
	if res.Code != http.StatusOK || svc.projectID != "proj-1" ||
		svc.projectSettingsInput != (definitionbiz.UpdateProjectSettingsInput{Name: "Beta", ExpectedName: "Alpha"}) ||
		!strings.Contains(res.Body.String(), `"name":"Beta"`) {
		t.Fatalf("UpdateProjectSettings mismatch: %d %s %+v", res.Code, res.Body, svc.projectSettingsInput)
	}

	svc.err = errs.Conflict("stale_project_settings", "项目信息已更新，请刷新后重试")
	res = do(http.MethodPut, "/open/v1/projects/proj-1/settings", `{"name":"Gamma","expectedName":"Alpha"}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"stale_project_settings"`) {
		t.Fatalf("stale UpdateProjectSettings mismatch: %d %s", res.Code, res.Body)
	}
}
