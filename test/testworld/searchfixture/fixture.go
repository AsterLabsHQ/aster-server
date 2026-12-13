// Package searchfixture connects integration tests and benchmarks to the
// production search read and write services without giving legacy packages a
// production dependency.
package searchfixture

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
)

type (
	Service             = querysearch.Service
	WriteService        = searchdata.Service
	Caller              = searchquery.Caller
	GlobalSearchInput   = searchquery.GlobalSearchInput
	GlobalSearchResult  = searchquery.GlobalSearchResult
	SearchGroup         = searchquery.SearchGroup
	SearchItem          = searchquery.SearchItem
	SearchSnippet       = searchquery.SearchSnippet
	SearchHighlight     = searchquery.SearchHighlight
	RecentSearchItem    = searchquery.RecentSearchItem
	RecentSearchItemRef = searchbiz.RecentSearchItemRef
	ReindexResult       = searchdata.ReindexResult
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
	return searchdata.NewService(platformdb.NewTxManager(conn))
}

func Writer() searchtx.Writer {
	return searchdata.Writer()
}

func SeedDemoRecordDocuments(tenantID, projectID string) func(context.Context, *sql.Tx) error {
	w := searchdata.Writer()
	return func(ctx context.Context, tx *sql.Tx) error {
		return w.SeedDemoRecordDocuments(ctx, tx, tenantID, projectID)
	}
}

func SeedDemoCatalogDocuments(tenantID, projectID string) func(context.Context, *sql.Tx) error {
	w := searchdata.Writer()
	return func(ctx context.Context, tx *sql.Tx) error {
		return w.SeedDemoCatalogDocuments(ctx, tx, tenantID, projectID)
	}
}

func MemberCaller(subject authz.Subject) Caller {
	return searchquery.MemberCaller(subject)
}

func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return searchquery.InstallationCaller(subject, tokenDigest)
}
