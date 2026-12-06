package store_test

import (
	"net/http"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/api"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

// memberAPI serves the API to actor: requests without a credential carry an access token issued to that member.
func memberAPI(t *testing.T, repo *store.Store, actor store.Principal) http.Handler {
	t.Helper()
	return memberAPIWithConfig(t, repo, actor, api.Config{})
}

func memberAPIWithConfig(t *testing.T, repo *store.Store, actor store.Principal, config api.Config) http.Handler {
	t.Helper()
	if config.Automation == nil {
		config.Automation = api.AutomationHTTPService(store.AutomationServiceForTest(repo))
	}
	if config.CrossSpace == nil {
		config.CrossSpace = api.CrossSpaceHTTPService(store.CrossSpaceServiceForTest(repo))
	}
	server := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	identity := identityServiceForTest(repo)
	spaces := api.NewDefinitionService(platformdb.NewTxManager(store.DefinitionDBForTest(repo)), identity)
	api.WithSpaceCommands(spaces)(repo)
	if config.Identity == nil {
		config.Identity = identity
	}
	must(t, api.Register(server, repo, config))
	issued, err := identity.IssueMemberAccessToken(t.Context(), identitySubjectForTest(actor), actor.MemberID, identityfixture.IssueMemberAccessTokenInput{Name: "integration test"})
	must(t, err)
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") == "" {
			request.Header.Set("Authorization", "Bearer "+issued.Token)
		}
		server.ServeHTTP(response, request)
	})
}
