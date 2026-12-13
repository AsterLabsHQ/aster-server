package search

import "context"

// Reader defines read-only search queries.
type Reader interface {
	GlobalSearch(ctx context.Context, caller Caller, input GlobalSearchInput) (GlobalSearchResult, error)
	SuggestSearch(ctx context.Context, caller Caller, query string) (GlobalSearchResult, error)
	RecentSearchItems(ctx context.Context, caller Caller) ([]RecentSearchItem, error)
}
