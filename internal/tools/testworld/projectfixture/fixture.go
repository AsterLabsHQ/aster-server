// Package projectfixture assembles the production services used by multi-domain integration tests.
package projectfixture

import (
	"database/sql"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/app/command/planschedule"
	"ones.local/backend/internal/app/command/reviewaction"
	querymetrics "ones.local/backend/internal/app/query/metrics"
	querypanorama "ones.local/backend/internal/app/query/panorama"
	querysearch "ones.local/backend/internal/app/query/search"
	queryviews "ones.local/backend/internal/app/query/views"
	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/domain/planning"
	domainsearch "ones.local/backend/internal/domain/search"
	"ones.local/backend/internal/domain/views"
	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
)

type World struct {
	db            *sql.DB
	Automation    *automation.Service
	CrossSpace    *crossspace.Service
	Definition    *definition.Service
	Identity      *identity.Service
	ImportExport  *importexport.Service
	Notifications *notification.Service
	OpenPlatform  *openplatform.Service
	Planning      *planning.Service
	PlanSchedule  *planschedule.Commands
	Nodes         workitem.NativeNodeFixture
	Reviews       *reviewaction.Service
	Views         *views.Service
	ViewsRead     *queryviews.Service
	Panorama      *querypanorama.Service
	Metrics       *querymetrics.Service
	Search        *querysearch.Service
	SearchWrite   *domainsearch.Service
	WorkItems     *workitem.Service
	WorkItemQuery *queryworkitem.Service
}

// DB returns the database used by this fixture for HTTP service wiring.
func (w *World) DB() *sql.DB { return w.db }

func New(conn *sql.DB, workItemOptions ...workitem.Option) *World {
	tx := platformdb.NewTxManager(conn)
	crossSpace := api.NewCrossSpaceService(conn)
	hooks := crossSpace.Hooks()
	deactivation := api.NewDefinitionService(tx, nil, hooks).ApplyProjectMemberDeactivation
	identities := identity.NewService(tx, identity.WithProjectMemberDeactivation(deactivation))
	workItems := api.NewWorkItemService(tx, hooks, workItemOptions...)
	planningService := api.NewPlanningService(tx)
	return &World{
		db:            conn,
		Automation:    api.NewAutomationService(conn),
		CrossSpace:    crossSpace,
		Definition:    api.NewDefinitionService(tx, identities, hooks),
		Identity:      identities,
		ImportExport:  api.NewImportExportService(tx, workItems, hooks),
		Notifications: api.NewNotificationService(tx, notification.ChannelConfig{}, nil, workItems.Pipeline()),
		OpenPlatform:  openplatform.NewService(tx),
		WorkItems:     workItems,
		Planning:      planningService,
		PlanSchedule:  planschedule.New(tx, planningService),
		Nodes:         workitem.NewNativeNodeFixture(workItems),
		Reviews:       api.NewReviewService(tx, workItems),
		Views:         api.NewViewsService(tx, planning.LoadRegionalHolidayLookupTx, hooks),
		ViewsRead:     queryviews.NewService(tx),
		Panorama:      querypanorama.NewService(tx),
		Metrics:       querymetrics.NewService(tx),
		Search:        querysearch.NewService(tx),
		SearchWrite:   domainsearch.NewService(tx),
		WorkItemQuery: queryworkitem.NewService(tx),
	}
}
