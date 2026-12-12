package api_test

import (
	"context"
	"testing"

	querysearch "ones.local/backend/internal/app/query/search"
	domainsearch "ones.local/backend/internal/domain/search"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func nativeSearchCaller(t *testing.T, actor testworld.Actor) querysearch.Caller {
	t.Helper()
	if actor.IsApplication() {
		bearer, err := actor.InstallationBearer()
		if err != nil {
			return querysearch.Caller{InstallationTokenDigest: [32]byte{1}}
		}
		return querysearch.InstallationCaller(bearer.Subject(), bearer.TokenDigest())
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return querysearch.Caller{}
	}
	return querysearch.MemberCaller(subject)
}

func globalSearchNative(t *testing.T, world *projectfixture.World, ctx context.Context, actor testworld.Actor, input querysearch.GlobalSearchInput) (querysearch.GlobalSearchResult, error) {
	t.Helper()
	return world.Search.GlobalSearch(ctx, nativeSearchCaller(t, actor), input)
}

func suggestSearchNative(t *testing.T, world *projectfixture.World, ctx context.Context, actor testworld.Actor, query string) (querysearch.GlobalSearchResult, error) {
	t.Helper()
	return world.Search.SuggestSearch(ctx, nativeSearchCaller(t, actor), query)
}

func recentSearchItemsNative(t *testing.T, world *projectfixture.World, ctx context.Context, actor testworld.Actor) ([]querysearch.RecentSearchItem, error) {
	t.Helper()
	return world.Search.RecentSearchItems(ctx, nativeSearchCaller(t, actor))
}

func recordRecentSearchItemNative(world *projectfixture.World, ctx context.Context, actor testworld.Actor, ref domainsearch.RecentSearchItemRef) error {
	return world.SearchWrite.RecordRecentSearchItem(ctx, notificationSubject(actor), ref)
}

func resolveSearchInstallation(world *projectfixture.World, ctx context.Context, rawToken string) (testworld.Actor, error) {
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, rawToken)
	if err != nil {
		return testworld.Actor{}, err
	}
	return testworld.ObserveActor(bearer.Subject(), bearer, ""), nil
}
