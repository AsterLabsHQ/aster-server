// Package projectfixture assembles the production services used by multi-domain integration tests.
package projectfixture

import (
	"database/sql"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"

	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	insightsproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/insights"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	"github.com/AsterLabsHQ/aster-server/internal/data/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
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
	PlanSchedule  *planningbiz.Usecase
	Nodes         workitem.NativeNodeFixture
	Reviews       *reviewbiz.Usecase
	Views         *views.Service
	ViewsRead     *queryviews.Service
	Panorama      *querypanorama.Service
	Metrics       *querymetrics.Service
	Search        *querysearch.Service
	SearchWrite   *searchdata.Service

	WorkItems        *workitem.Service
	WorkItemQuery    *queryworkitem.Service
	WorkItemProjects workitemquery.ProjectReader
}

// DB returns the database used by this fixture for HTTP service wiring.
func (w *World) DB() *sql.DB { return w.db }

func New(conn *sql.DB, workItemOptions ...workitem.Option) *World {
	return NewWithIdentityKey(conn, nil, workItemOptions...)
}

func NewWithIdentityKey(conn *sql.DB, key []byte, workItemOptions ...workitem.Option) *World {
	tx := platformdb.NewTxManager(conn)
	crossSpace := datafixture.NewCrossSpaceService(conn)
	hooks := crossSpace.Hooks()
	secrets, err := identity.NewSecrets(key)
	if err != nil {
		panic(err)
	}
	identities := membership.NewIdentityRepo(tx, membership.NewDeactivationCleanup(), membership.NewInvitationRoles(), secrets, nil)
	workItems := datafixture.NewWorkItemService(tx, hooks, workItemOptions...)
	planningService := datafixture.NewPlanningService(tx, nil)
	return &World{
		db:            conn,
		Automation:    datafixture.NewAutomationService(conn),
		CrossSpace:    crossSpace,
		Definition:    datafixture.NewDefinitionService(tx, identities, hooks),
		Identity:      identities,
		ImportExport:  datafixture.NewImportExportService(tx, workItems, hooks),
		Notifications: projectproviders.NewNotificationService(tx, notification.ChannelConfig{}, nil, workItems.Pipeline()),
		OpenPlatform:  openplatform.NewService(tx),
		WorkItems:     workItems,
		Planning:      planningService,
		PlanSchedule:  planningbiz.NewUsecase(planningService),
		Nodes:         workitem.NewNativeNodeFixture(workItems),
		Reviews:       reviewbiz.NewUsecase(workitemproviders.NewReviewRepo(tx, workItems)),
		Views:         insightsproviders.NewViewsService(tx, planning.LoadRegionalHolidayLookupTx),
		ViewsRead:     queryviews.NewService(tx),
		Panorama:      querypanorama.NewService(tx),
		Metrics:       querymetrics.NewService(tx),
		Search:        querysearch.NewService(tx),
		SearchWrite:   searchdata.NewService(tx),

		WorkItemQuery:    workitemproviders.NewQueryService(tx),
		WorkItemProjects: workitemproviders.NewProjectReader(tx),
	}
}
