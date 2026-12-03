package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func installConfigurationTestApp(t *testing.T, repo *store.Store, tenantAdmin store.Principal, name string) store.Principal {
	t.Helper()
	ctx := t.Context()
	scopes := []string{store.ApplicationScopeProjectsRead}
	app, err := repo.CreateApplication(ctx, tenantAdmin, store.CreateApplicationInput{Name: name, Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := repo.InstallApplication(ctx, tenantAdmin, store.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	return issueEventTestPrincipal(t, repo, credential, nil)
}
