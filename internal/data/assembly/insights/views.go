package insights

import (
	"context"
	"database/sql"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
	viewsdata "github.com/AsterLabsHQ/aster-server/internal/data/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewViewsService connects view commands with the definition, work-item,
// panorama, and metrics owners inside the caller's write transaction.
func NewViewsService(tx *platformdb.TxManager, holidays func(context.Context, *sql.Tx, string) (*planningbiz.RegionalHolidayLookup, error), hooks crossspacetx.Hooks) *viewsdata.Service {
	events := eventwriter.NewWriter(hooks, projectevents.New(notification.ProjectEventWriter()))
	return viewsdata.NewService(tx, viewstx.Collaborators{
		SpaceAudit:         definition.AppendSpaceEventTx,
		CatalogSearchTitle: viewstx.CatalogSearchTitleWriterFunc(searchdata.Writer().WriteCatalogTitle),
		ProjectEvents: viewstx.ProjectEventWriterFunc(func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
			return events.AppendProjectEvent(ctx, tx, workitemmodel.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID},
				projectID, eventType, workitemmodel.ProjectEventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
		}),
		SnapshotCalculator: querymetrics.SnapshotCalculator(holidays, definition.AuthorizeDetailMetricSnapshotTx),
		ProjectViews:       viewsdata.ProjectViewCommands(definition.ReadProjectViewCatalogTx, identity.RequireTenantAdminTx),
		PanoramaViews:      querypanorama.ViewCommands(viewsdata.CheckPanoramaViewRecordsTx),
		Metrics: querymetrics.ViewCommands(workitem.AuthorizeViewInstallationTx, workitem.AuthorizeViewInstallationProjectTx,
			viewsdata.FindPanoramaMetricCommandSourceTx),
		RelatedViewSettings: workitem.RelatedViewSettingsCommands(),
	})
}

func NewViewsRepo(tx *platformdb.TxManager, hooks crossspacetx.Hooks) *viewsdata.Service {
	return NewViewsService(tx, planning.LoadRegionalHolidayLookupTx, hooks)
}
