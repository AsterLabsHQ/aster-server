package bench

import (
	"database/sql"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning/scheduling"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem/pipeline"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func benchmarkCrossSpace(db *sql.DB) *crossspace.Service {
	return pipeline.NewCrossSpaceRepo(platformdb.NewTxManager(db), workitembiz.NewCreationUsecase())
}

func benchmarkWorkItems(tx *platformdb.TxManager, crossSpace crossspacetx.Hooks) *workitemdata.Service {
	return pipeline.NewWorkItemService(tx, crossSpace, nil, workitembiz.NewCreationUsecase(), review.Writer(), pipeline.FullPlanningHooks(), nil)
}

func benchmarkPlanning(tx *platformdb.TxManager, authorize planning.PlatformCalendarAuthorization) *planning.Service {
	crossSpaceHooks := benchmarkCrossSpace(tx.DB()).Hooks()
	svc := scheduling.NewPlanningService(tx, authorize, crossSpaceHooks)
	pipeline.NewWorkItemService(tx, crossSpaceHooks, svc, workitembiz.NewCreationUsecase(), review.Writer(), pipeline.FullPlanningHooks(), nil)
	return svc
}

func benchmarkDefinition(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, hooks crossspacetx.Hooks) *definition.Service {
	return projectproviders.NewDefinitionRepo(tx, identities, hooks, benchmarkWorkItems(tx, hooks), projectproviders.NewProjectMemberCleanup(hooks, membership.NewDeactivationCleanup()))
}

func benchmarkAutomation(db *sql.DB) *automation.Service {
	hooks := benchmarkCrossSpace(db).Hooks()
	return projectproviders.NewAutomationRepo(db, hooks, benchmarkWorkItems(platformdb.NewTxManager(db), hooks), projectproviders.AutomationExecution)
}
