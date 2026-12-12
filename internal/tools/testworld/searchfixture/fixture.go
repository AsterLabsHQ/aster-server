// Package searchfixture connects integration tests and benchmarks to the
// production search read and write services without giving legacy packages a
// production dependency.
package searchfixture

import (
	"context"
	"database/sql"

	querysearch "ones.local/backend/internal/app/query/search"
	"ones.local/backend/internal/contracts/searchcontract"
	domainsearch "ones.local/backend/internal/domain/search"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
)

type (
	Service             = querysearch.Service
	WriteService        = domainsearch.Service
	Caller              = querysearch.Caller
	GlobalSearchInput   = querysearch.GlobalSearchInput
	GlobalSearchResult  = querysearch.GlobalSearchResult
	SearchGroup         = querysearch.SearchGroup
	SearchItem          = querysearch.SearchItem
	SearchSnippet       = querysearch.SearchSnippet
	SearchHighlight     = querysearch.SearchHighlight
	RecentSearchItem    = querysearch.RecentSearchItem
	RecentSearchItemRef = domainsearch.RecentSearchItemRef
	ReindexResult       = domainsearch.ReindexResult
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

func NewWriteService(conn *sql.DB) *WriteService {
	return domainsearch.NewService(platformdb.NewTxManager(conn))
}

func Writer() searchcontract.Writer {
	return domainsearch.Writer()
}

func SeedDemoRecordDocuments(tenantID, projectID string) func(context.Context, *sql.Tx) error {
	w := domainsearch.Writer()
	return func(ctx context.Context, tx *sql.Tx) error {
		return w.SeedDemoRecordDocuments(ctx, tx, tenantID, projectID)
	}
}

func SeedDemoCatalogDocuments(tenantID, projectID string) func(context.Context, *sql.Tx) error {
	w := domainsearch.Writer()
	return func(ctx context.Context, tx *sql.Tx) error {
		return w.SeedDemoCatalogDocuments(ctx, tx, tenantID, projectID)
	}
}

func MemberCaller(subject authz.Subject) Caller {
	return querysearch.MemberCaller(subject)
}

func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return querysearch.InstallationCaller(subject, tokenDigest)
}
