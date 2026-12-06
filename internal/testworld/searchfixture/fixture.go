// Package searchfixture connects integration tests and benchmarks to the
// production search query service without giving legacy packages a production
// dependency.
package searchfixture

import (
	"database/sql"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	querysearch "ones.local/backend/internal/query/search"
)

type (
	Service            = querysearch.Service
	Caller             = querysearch.Caller
	GlobalSearchInput  = querysearch.GlobalSearchInput
	GlobalSearchResult = querysearch.GlobalSearchResult
	SearchGroup        = querysearch.SearchGroup
	SearchItem         = querysearch.SearchItem
	SearchSnippet      = querysearch.SearchSnippet
	SearchHighlight    = querysearch.SearchHighlight
	RecentSearchItem   = querysearch.RecentSearchItem
)

const (
	SearchWorkItems = querysearch.SearchWorkItems
	SearchViews     = querysearch.SearchViews
	SearchCharts    = querysearch.SearchCharts
	SearchProjects  = querysearch.SearchProjects
)

func New(conn *sql.DB) *Service {
	return querysearch.NewService(platformdb.NewTxManager(conn))
}

func MemberCaller(subject authz.Subject) Caller {
	return querysearch.MemberCaller(subject)
}

func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return querysearch.InstallationCaller(subject, tokenDigest)
}
