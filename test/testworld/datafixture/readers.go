package datafixture

import (
	"database/sql"

	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	queryschedule "github.com/AsterLabsHQ/aster-server/internal/data/query/schedule"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
)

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
	return workitemproviders.NewQueryService(platformdb.NewTxManager(db))
}
