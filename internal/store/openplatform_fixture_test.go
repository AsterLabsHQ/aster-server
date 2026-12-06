package store_test

import (
	"context"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func openPlatformTestService(repo *store.Store) *openplatformfixture.Service {
	return openplatformfixture.New(store.OpenPlatformDBForTest(repo))
}

func openPlatformSubject(principal store.Principal) authz.Subject {
	subject, _ := principal.AuthorizationSubject()
	return subject
}

func openPlatformBearer(principal store.Principal) authz.InstallationBearer {
	bearer, _ := principal.InstallationBearer()
	return bearer
}

func openPlatformEventActor(principal store.Principal) openplatformfixture.EventActor {
	return openplatformfixture.EventActor{Subject: openPlatformSubject(principal), Bearer: openPlatformBearer(principal)}
}

func resolveOpenPlatformTestPrincipal(ctx context.Context, repo *store.Store, rawToken string) (store.Principal, error) {
	bearer, err := openPlatformTestService(repo).ResolveApplicationToken(ctx, rawToken)
	if err != nil {
		return store.Principal{}, err
	}
	return store.PrincipalFromInstallationBearer(bearer)
}
