package data

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/importsession"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func NewCrossSpaceHooks(repo *crossspace.Service) crossspacetx.Hooks { return repo.Hooks() }

func NewProjectMemberCleanup(hooks crossspacetx.Hooks) definition.ProjectMemberWorkItemCleanup {
	return definitionProjectMemberCleanup{events: newProjectEvents(hooks)}
}

func NewIdentityRepo(tx *platformdb.TxManager, cleanup definition.ProjectMemberWorkItemCleanup) *identity.Service {
	deactivate := func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error {
		return definition.ApplyProjectMemberDeactivation(ctx, tx, cleanup, subject, requestID, projectID, memberID)
	}
	return identity.NewService(tx, identity.WithProjectMemberDeactivation(deactivate))
}

func NewDefinitionRepo(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, hooks crossspacetx.Hooks, items *workitem.Service, cleanup definition.ProjectMemberWorkItemCleanup) *definition.Service {
	return newDefinitionService(tx, identities, hooks, items, cleanup)
}

func NewHolidayImporter(tx *platformdb.TxManager) *planning.HolidayCalendarService {
	return planning.NewHolidayCalendarService(tx, nil)
}

func NewPlanningRepo(tx *platformdb.TxManager, hooks crossspacetx.Hooks, identities *identity.Service, items *workitem.Service, cfg conf.Config) *planning.Service {
	var authorize planning.PlatformCalendarAuthorization
	if cfg.Role == conf.RoleServe {
		authorize = identities.RequirePlatformAdminSessionTx
	}
	plans := newPlanningService(tx, authorize, hooks)
	plans.BindWorkItemWriter(items.Writer())
	return plans
}

func NewNotificationIntentReader() workitemtx.NotificationIntentReader {
	return workitemtx.NotificationIntentReader{
		Seed:           notification.NotificationActionSeedTx,
		CheckCandidate: notification.CheckNotificationActionCandidateTx,
	}
}

func NewWorkItemRepo(tx *platformdb.TxManager, hooks crossspacetx.Hooks,
	creation *workitembiz.CreationUsecase, actions workitemtx.NotificationIntentReader,
	cfg conf.Config, store filestore.Store,
) *workitem.Service {
	return composeWorkItemService(tx, hooks, newEmbeddedPlanningService(tx, hooks), creation, []workitem.Option{
		workitem.WithNotificationIntentReader(actions),
		workitem.WithFileStore(store),
		workitem.WithFileLimits(filesbiz.Limits{
			MaxBytes: cfg.FileMaxBytes, ProjectBytes: cfg.FileProjectBytes, DerivedBytes: cfg.FileDerivedBytes,
		}),
	})
}

func NewImportRepo(tx *platformdb.TxManager, items *workitem.Service, plans *planning.Service, hooks crossspacetx.Hooks) *importexport.Service {
	return importsession.New(tx, items, plans, newProjectEvents(hooks), notification.Writer())
}

func NewViewsRepo(tx *platformdb.TxManager, hooks crossspacetx.Hooks) *views.Service {
	return NewViewsService(tx, planning.LoadRegionalHolidayLookupTx, hooks)
}
