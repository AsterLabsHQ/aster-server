package openplatform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
)

type grantStore struct {
	openplatformbiz.Repo
	input openplatformbiz.SetApplicationProjectGrantInput
}

func (s *grantStore) PutApplicationProjectGrant(_ context.Context, _ authz.Subject, _, installationID, projectID string, input openplatformbiz.SetApplicationProjectGrantInput) (openplatformbiz.ApplicationProjectGrant, error) {
	s.input = input
	return openplatformbiz.ApplicationProjectGrant{
		InstallationID: installationID, ProjectID: projectID, Role: input.Role,
		AutomationAssign: input.AutomationAssign != nil && *input.AutomationAssign,
	}, nil
}

func TestSetApplicationProjectGrantAutomationAssign(t *testing.T) {
	store := &grantStore{}
	handler := NewHandler(store, nil, Hooks{
		ReadJSON: func(ctx kratoshttp.Context, dst any) bool {
			return json.NewDecoder(ctx.Request().Body).Decode(dst) == nil
		},
	})
	server := kratoshttp.NewServer()
	server.Route("/").Handle(http.MethodPut, "/open/v1/application-installations/{installationId}/projects/{projectId}", func(ctx kratoshttp.Context) error {
		return handler.setApplicationProjectGrant(ctx, openplatformbiz.EventActor{}, "request")
	})
	for _, test := range []struct {
		body    string
		present bool
		value   bool
	}{
		{`{"role":"editor","automationAssign":true}`, true, true},
		{`{"role":"editor","automationAssign":false}`, true, false},
		{`{"role":"editor"}`, false, false},
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/open/v1/application-installations/install/projects/project", strings.NewReader(test.body)))
		got := store.input.AutomationAssign
		if (got != nil) != test.present || (got != nil && *got != test.value) {
			t.Fatalf("body %s lost automationAssign presence or value", test.body)
		}
		var grant openplatformbiz.ApplicationProjectGrant
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &grant) != nil ||
			grant.Role != "editor" || grant.InstallationID != "install" || grant.ProjectID != "project" || grant.AutomationAssign != test.value {
			t.Fatalf("unexpected grant: %d %s", response.Code, response.Body)
		}
	}
}
