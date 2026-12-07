package store_test

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/searchfixture"
)

func searchTestService(repo *store.Store) *searchfixture.Service {
	return searchfixture.New(store.OpenPlatformDBForTest(repo))
}

func searchTestWriteService(repo *store.Store) *searchfixture.WriteService {
	return searchfixture.NewWriteService(store.OpenPlatformDBForTest(repo))
}

func newSearchTestStore(conn *sql.DB, options ...store.StoreOption) *store.Store {
	return store.New(conn, append(options, store.WithSearchWriter(searchfixture.Writer()))...)
}

func seedDemoForTest(ctx context.Context, db *sql.DB) error {
	return store.SeedDemo(ctx, db,
		searchfixture.SeedDemoRecordDocuments(store.DemoTenantID, store.DemoProjectID),
		searchfixture.SeedDemoCatalogDocuments(store.DemoTenantID, store.DemoProjectID),
	)
}

func searchTestCaller(actor store.Principal) searchfixture.Caller {
	if actor.IsApplication() {
		bearer, err := actor.InstallationBearer()
		if err != nil {
			return searchfixture.Caller{InstallationTokenDigest: [32]byte{1}}
		}
		return searchfixture.InstallationCaller(bearer.Subject(), bearer.TokenDigest())
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return searchfixture.Caller{}
	}
	return searchfixture.MemberCaller(subject)
}

func searchTestWriteSubject(actor store.Principal) authz.Subject {
	subject, err := actor.AuthorizationSubject()
	if err == nil {
		return subject
	}
	if actor.IsApplication() {
		installID := actor.InstallationID
		if installID == "" {
			installID = "test-installation"
		}
		install, _ := authz.NewInstallationSubject(actor.TenantID, actor.AppID, installID)
		if actor.MemberID != "" {
			if member, err := authz.NewMemberSubject(actor.TenantID, actor.MemberID); err == nil {
				if delegated, err := authz.NewDelegatedSubject(install, member); err == nil {
					return delegated
				}
			}
		}
		return install
	}
	return authz.Subject{}
}

func globalSearch(repo *store.Store, ctx context.Context, actor store.Principal, input searchfixture.GlobalSearchInput) (searchfixture.GlobalSearchResult, error) {
	return searchTestService(repo).GlobalSearch(ctx, searchTestCaller(actor), input)
}

func suggestSearch(repo *store.Store, ctx context.Context, actor store.Principal, query string) (searchfixture.GlobalSearchResult, error) {
	return searchTestService(repo).SuggestSearch(ctx, searchTestCaller(actor), query)
}

func recentSearchItems(repo *store.Store, ctx context.Context, actor store.Principal) ([]searchfixture.RecentSearchItem, error) {
	return searchTestService(repo).RecentSearchItems(ctx, searchTestCaller(actor))
}

func recordRecentSearchItem(repo *store.Store, ctx context.Context, actor store.Principal, ref searchfixture.RecentSearchItemRef) error {
	return searchTestWriteService(repo).RecordRecentSearchItem(ctx, searchTestWriteSubject(actor), ref)
}

func reindexSearch(repo *store.Store, ctx context.Context, projectID string) (searchfixture.ReindexResult, error) {
	return searchTestWriteService(repo).ReindexSearch(ctx, projectID)
}
