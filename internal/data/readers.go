package data

import (
	"context"
	"database/sql"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	queryschedule "github.com/AsterLabsHQ/aster-server/internal/data/query/schedule"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
)

// QuerySet binds read-only query ports to the shared transaction manager.
var QuerySet = wire.NewSet(
	querymetrics.NewService, wire.Bind(new(metricsquery.Reader), new(*querymetrics.Service)),
	querypanorama.NewService, wire.Bind(new(panoramaquery.Reader), new(*querypanorama.Service)),
	queryschedule.NewService, wire.Bind(new(schedulequery.Reader), new(*queryschedule.Service)),
	querysearch.NewService, wire.Bind(new(searchquery.Reader), new(*querysearch.Service)),
	queryviews.NewService, wire.Bind(new(viewsquery.Reader), new(*queryviews.Service)),
	queryworkitem.NewService, wire.Bind(new(workitemquery.Reader), new(*queryworkitem.Service)),
)

// NewMemberTokenHumanCheck checks the resolved membership, including for tokens
// issued before agent member tokens became read-only.
func NewMemberTokenHumanCheck(db *sql.DB) func(context.Context, authz.Subject) (bool, error) {
	return func(ctx context.Context, member authz.Subject) (bool, error) {
		return authzread.IsHumanMember(ctx, db, member)
	}
}

// NewViewsReader constructs the read-only views query service backed by db.
func NewViewsReader(db *sql.DB) viewsquery.Reader {
	return queryviews.NewService(platformdb.NewTxManager(db))
}

// NewScheduleReader constructs the read-only schedule query service backed by db.
func NewScheduleReader(db *sql.DB) schedulequery.Reader {
	return queryschedule.NewService(platformdb.NewTxManager(db))
}

// NewSearchReader constructs the read-only search query service backed by db.
func NewSearchReader(db *sql.DB) searchquery.Reader {
	return querysearch.NewService(platformdb.NewTxManager(db))
}

// NewSearchWriter constructs the search write service backed by db.
func NewSearchWriter(db *sql.DB) searchbiz.Repo {
	return searchdata.NewService(platformdb.NewTxManager(db))
}

// NewPanoramaReader constructs the read-only panorama query service backed by db.
func NewPanoramaReader(db *sql.DB) panoramaquery.Reader {
	return querypanorama.NewService(platformdb.NewTxManager(db))
}

// NewMetricsReader constructs the read-only metrics query service backed by db.
func NewMetricsReader(db *sql.DB) metricsquery.Reader {
	return querymetrics.NewService(platformdb.NewTxManager(db))
}

// NewWorkItemQueryReader constructs the read-only work-item query/export service backed by db.
func NewWorkItemQueryReader(db *sql.DB) workitemquery.Reader {
	return queryworkitem.NewService(platformdb.NewTxManager(db))
}
