package server_test

import (
	"context"
	"testing"

	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func nativeSearchCaller(t *testing.T, actor testworld.Actor) searchquery.Caller {
	t.Helper()
	if actor.IsApplication() {
		bearer, err := actor.InstallationBearer()
		if err != nil {
			return searchquery.Caller{InstallationTokenDigest: [32]byte{1}}
		}
		return searchquery.InstallationCaller(bearer.Subject(), bearer.TokenDigest())
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return searchquery.Caller{}
	}
	return searchquery.MemberCaller(subject)
}

func globalSearchNative(t *testing.T, world *projectfixture.World, ctx context.Context, actor testworld.Actor, input searchquery.GlobalSearchInput) (searchquery.GlobalSearchResult, error) {
	t.Helper()
	return world.Search.GlobalSearch(ctx, nativeSearchCaller(t, actor), input)
}

func suggestSearchNative(t *testing.T, world *projectfixture.World, ctx context.Context, actor testworld.Actor, query string) (searchquery.GlobalSearchResult, error) {
	t.Helper()
	return world.Search.SuggestSearch(ctx, nativeSearchCaller(t, actor), query)
}

func recentSearchItemsNative(t *testing.T, world *projectfixture.World, ctx context.Context, actor testworld.Actor) ([]searchquery.RecentSearchItem, error) {
	t.Helper()
	return world.Search.RecentSearchItems(ctx, nativeSearchCaller(t, actor))
}

func recordRecentSearchItemNative(world *projectfixture.World, ctx context.Context, actor testworld.Actor, ref searchbiz.RecentSearchItemRef) error {
	return world.SearchWrite.RecordRecentSearchItem(ctx, notificationSubject(actor), ref)
}

func resolveSearchInstallation(world *projectfixture.World, ctx context.Context, rawToken string) (testworld.Actor, error) {
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, rawToken)
	if err != nil {
		return testworld.Actor{}, err
	}
	return testworld.ObserveActor(bearer.Subject(), bearer, ""), nil
}
