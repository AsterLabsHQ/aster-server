package api_test

import (
	"net/http"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func memberTestHandler(t *testing.T, world *projectfixture.World, actor testworld.Actor, config api.Config) http.Handler {
	t.Helper()
	if config.Automation == nil {
		config.Automation = api.AutomationHTTPService(world.Automation)
	}
	if config.CrossSpace == nil {
		config.CrossSpace = api.CrossSpaceHTTPService(world.CrossSpace)
	}
	if config.Definition == nil {
		config.Definition = world.Definition
	}
	if config.WorkItem == nil {
		config.WorkItem = world.WorkItems
	}
	if config.Identity == nil {
		config.Identity = world.Identity
	}
	server := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	must(t, api.Register(server, tenantHTTPConfig(world.DB(), config, world.Identity)))
	host, err := orgHostForFixture(t.Context(), world.Identity, actor.TenantID)
	must(t, err)
	issued, err := world.Identity.IssueMemberAccessToken(t.Context(), identityTestSubject(t, actor), actor.MemberID,
		identity.IssueMemberAccessTokenInput{Name: "integration test"})
	must(t, err)
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Host == "" || request.Host == "example.com" {
			request = request.Clone(request.Context())
			request.Host = host
		}
		if request.Header.Get("Authorization") == "" {
			request.Header.Set("Authorization", "Bearer "+issued.Token)
		}
		server.ServeHTTP(response, request)
	})
}
