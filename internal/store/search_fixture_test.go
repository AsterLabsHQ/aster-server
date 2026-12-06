package store_test

import (
	"context"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/searchfixture"
)

func searchTestService(repo *store.Store) *searchfixture.Service {
	return searchfixture.New(store.OpenPlatformDBForTest(repo))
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

func globalSearch(repo *store.Store, ctx context.Context, actor store.Principal, input searchfixture.GlobalSearchInput) (searchfixture.GlobalSearchResult, error) {
	return searchTestService(repo).GlobalSearch(ctx, searchTestCaller(actor), input)
}

func suggestSearch(repo *store.Store, ctx context.Context, actor store.Principal, query string) (searchfixture.GlobalSearchResult, error) {
	return searchTestService(repo).SuggestSearch(ctx, searchTestCaller(actor), query)
}

func recentSearchItems(repo *store.Store, ctx context.Context, actor store.Principal) ([]searchfixture.RecentSearchItem, error) {
	return searchTestService(repo).RecentSearchItems(ctx, searchTestCaller(actor))
}
