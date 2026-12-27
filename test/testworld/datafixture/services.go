// Package datafixture builds isolated repository graphs for integration tests.
package datafixture

import (
	"database/sql"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning/scheduling"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem/pipeline"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func NewCrossSpaceService(db *sql.DB) *crossspace.Service {
	return pipeline.NewCrossSpaceRepo(platformdb.NewTxManager(db), workitembiz.NewCreationUsecase())
}

func NewWorkItemService(tx *platformdb.TxManager, crossSpace crossspacetx.Hooks, opts ...workitemdata.Option) *workitemdata.Service {
	opts = append(opts, workitemdata.WithHandoverReader(queryworkitem.ReadMemberHandoverTx))
	return pipeline.NewWorkItemService(tx, crossSpace, nil, workitembiz.NewCreationUsecase(), review.Writer(), pipeline.FullPlanningHooks(), opts)
}

func NewPlanningService(tx *platformdb.TxManager, authorize planning.PlatformCalendarAuthorization) *planning.Service {
	var crossSpaceHooks crossspacetx.Hooks
	if tx != nil && tx.DB() != nil {
		crossSpaceHooks = NewCrossSpaceService(tx.DB()).Hooks()
	}
	svc := scheduling.NewPlanningService(tx, authorize, crossSpaceHooks)
	if tx != nil && tx.DB() != nil {
		pipeline.NewWorkItemService(tx, crossSpaceHooks, svc, workitembiz.NewCreationUsecase(), review.Writer(), pipeline.FullPlanningHooks(), nil)
	}
	return svc
}

func NewDefinitionService(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, hooks crossspacetx.Hooks, opts ...definition.Option) *definition.Service {
	return projectproviders.NewDefinitionService(tx, identities, hooks, NewWorkItemService(tx, hooks), projectproviders.NewProjectMemberCleanup(hooks, membership.NewDeactivationCleanup()), opts...)
}

func NewAutomationService(db *sql.DB) *automation.Service {
	hooks := NewCrossSpaceService(db).Hooks()
	return projectproviders.NewAutomationRepo(db, hooks, NewWorkItemService(platformdb.NewTxManager(db), hooks), projectproviders.AutomationExecution)
}

func NewImportExportService(tx *platformdb.TxManager, workItems *workitemdata.Service, hooks crossspacetx.Hooks) *importexport.Service {
	return workitemproviders.NewImportRepo(tx, workItems, NewPlanningService(tx, nil), hooks)
}

func NewExportService(tx *platformdb.TxManager, files importexport.ExportFiles) *importexport.Exports {
	var store filestore.Store
	if files != nil {
		store = struct {
			filestore.Store
			importexport.ExportFiles
		}{ExportFiles: files}
	}
	return workitemproviders.NewExportRepo(tx, workitemproviders.NewQueryService(tx), store)
}
