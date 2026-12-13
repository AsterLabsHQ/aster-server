package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
)

type projectPermissionPreviewStore struct {
	definitionTestService
	actor   definitionbiz.Actor
	project string
	input   definitionbiz.ProjectPermissionPreviewInput
}

func (s *projectPermissionPreviewStore) PreviewProjectPermissions(_ context.Context, actor definitionbiz.Actor, project string, input definitionbiz.ProjectPermissionPreviewInput) (definitionbiz.ProjectPermissionPreview, error) {
	s.actor, s.project, s.input = actor, project, input
	return definitionbiz.ProjectPermissionPreview{ConfigRevision: 3, MemberID: input.MemberID, TypeID: input.TypeID,
		Record: &definitionbiz.ProjectRecordPermissionPreview{
			TeamWorkload: definitionbiz.ProjectPermissionDecision{Reason: "team_workload_forbidden"},
		},
	}, nil
}

func (s *projectPermissionPreviewStore) ResolveApplicationToken(_ context.Context, token string) (authz.InstallationBearer, error) {
	return fixtureInstallationBearer("tenant", "app", "installation", token)
}

func TestProjectPermissionPreviewRoute(t *testing.T) {
	const path = "/open/v1/projects/project-1/permissions:preview"
	const validBody = `{"memberId":"member-2","typeId":"issue","recordId":"record-1"}`
	for _, tc := range []struct {
		name   string
		token  string
		body   string
		status int
	}{
		{"valid", testToken, validBody, http.StatusOK},
		{"no authentication", "", validBody, http.StatusUnauthorized},
		{"application identity", openplatformbiz.ApplicationTokenPrefix + "preview-test", validBody, http.StatusForbidden},
		{"spoofed tenant", testToken, `{"memberId":"member-2","typeId":"issue","tenantId":"other"}`, http.StatusBadRequest},
		{"ambiguous member", testToken, `{"memberId":"member-2","MemberId":"member-3","typeId":"issue"}`, http.StatusBadRequest},
		{"null record", testToken, `{"memberId":"member-2","typeId":"issue","recordId":null}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectPermissionPreviewStore{}
			server := testServer(t, data)
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status or cache header mismatch: %d %q %s", response.Code, response.Header().Get("Cache-Control"), response.Body)
			}
			if tc.status != http.StatusOK {
				if data.project != "" {
					t.Fatal("request reached storage")
				}
				return
			}
			if data.actor.MemberID() != "member" || data.actor.TenantID() != "tenant" || data.project != "project-1" ||
				data.input.MemberID != "member-2" || data.input.TypeID != "issue" || data.input.RecordID != "record-1" ||
				!strings.Contains(response.Body.String(), `"configRevision":3`) ||
				!strings.Contains(response.Body.String(), `"teamWorkload":{"allowed":false,"reason":"team_workload_forbidden"}`) {
				t.Fatalf("scope or inputs did not survive the route: %+v %s", data, response.Body)
			}
		})
	}
}
