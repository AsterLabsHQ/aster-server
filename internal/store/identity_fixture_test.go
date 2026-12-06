package store_test

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

func identityServiceForTest(repo *store.Store) *identityfixture.Service {
	return identityfixture.NewWithProjectMemberDeactivation(store.IdentityDBForTest(repo), store.ApplyProjectMemberDeactivation)
}

func identitySubjectForTest(actor store.Principal) authz.Subject {
	subject, _ := actor.AuthorizationSubject()
	return subject
}

func resolveIdentityTokenForTest(ctx context.Context, repo *store.Store, raw string) (store.Principal, error) {
	subject, err := identityServiceForTest(repo).ResolveMemberAccessToken(ctx, raw)
	if err != nil {
		return store.Principal{}, err
	}
	return store.Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}, nil
}

func newIdentityStoreForTest(conn *sql.DB, options ...store.StoreOption) *store.Store {
	service := identityfixture.NewWithProjectMemberDeactivation(conn, store.ApplyProjectMemberDeactivation)
	options = append(options, store.WithSpacePermissionGroupMutations(service))
	return store.New(conn, options...)
}
