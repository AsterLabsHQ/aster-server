package insights

import (
	"github.com/google/wire"

	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	queryschedule "github.com/AsterLabsHQ/aster-server/internal/data/query/schedule"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
)

// QuerySet binds read-only query ports to the shared transaction manager.
var QuerySet = wire.NewSet(
	querymetrics.NewService, wire.Bind(new(metricsquery.Reader), new(*querymetrics.Service)),
	querypanorama.NewService, wire.Bind(new(panoramaquery.Reader), new(*querypanorama.Service)),
	queryschedule.NewService, wire.Bind(new(schedulequery.Reader), new(*queryschedule.Service)),
	querysearch.NewService, wire.Bind(new(searchquery.Reader), new(*querysearch.Service)),
	queryviews.NewService, wire.Bind(new(viewsquery.Reader), new(*queryviews.Service)),
)
