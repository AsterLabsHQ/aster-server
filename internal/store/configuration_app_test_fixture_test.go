package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func installConfigurationTestApp(t *testing.T, repo *store.Store, tenantAdmin store.Principal, name string) store.Principal {
	t.Helper()
	ctx := t.Context()
	scopes := []string{store.ApplicationScopeProjectsRead}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(tenantAdmin), tenantAdmin.RequestID, openplatformfixture.CreateApplicationInput{Name: name, Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(tenantAdmin), tenantAdmin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	return issueEventTestPrincipal(t, repo, credential, nil)
}
