package api

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/importexportkit"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/workitemkit"
)

func planningActorFromImportExport(actor importexportkit.Actor) planningkit.Actor {
	return planningkit.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}
}

func workItemCreateInputFromImportExport(input importexportkit.CreateRecordInput) workitemkit.CreateWorkItemInput {
	return workitemkit.CreateWorkItemInput{
		TypeID:      input.TypeID,
		Title:       input.Title,
		Values:      input.Values,
		OwnerID:     input.OwnerID,
		AssigneeIDs: input.AssigneeIDs,
	}
}

// NewImportExportService connects the import domain to the transaction-bound
// project authorization, direct domain/workitem record pipeline, domain/planning
// create-time date-rule planning, and event writers.
func NewImportExportService(tx *platformdb.TxManager, repo *store.Store) *importexport.Service {
	workItems := NewWorkItemService(tx, repo)
	if repo != nil {
		repo.BindWorkItemPipeline(workItems.Pipeline())
	}
	planningSvc := NewPlanningService(tx)
	planningSvc.BindWorkItemWriter(workItems.Writer())
	collaborators := store.ImportExportProjectCollaborators(workItems.Pipeline())
	execution := repo.ImportExportExecutionCollaborators()
	execution.HasDateRuleDefaults = func(ctx context.Context, sqlTx *sql.Tx, actor importexportkit.Actor, projectID string) (bool, error) {
		return planningSvc.HasCreateRecordDateRuleDefaultsTx(ctx, sqlTx, planningActorFromImportExport(actor), projectID)
	}
	execution.LockDateRuleMember = func(ctx context.Context, sqlTx *sql.Tx, actor importexportkit.Actor) error {
		return planningSvc.LockCreateRecordDateRuleMemberAccountTx(ctx, sqlTx, planningActorFromImportExport(actor))
	}
	execution.PrepareDateRulePlanner = func(ctx context.Context, sqlTx *sql.Tx, actor importexportkit.Actor, projectID string, revision int64, typeID string) (importexportkit.DateRulePlanner, error) {
		planner, err := planningSvc.PrepareCreateRecordDateRulePlannerTx(ctx, sqlTx, planningActorFromImportExport(actor), projectID, revision, typeID)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, row importexportkit.CreateRecordInput) importexportkit.DateRulePlan {
			return planner(ctx, workItemCreateInputFromImportExport(row))
		}, nil
	}
	collaborators.Execution = execution
	return importexport.NewService(tx, collaborators)
}
