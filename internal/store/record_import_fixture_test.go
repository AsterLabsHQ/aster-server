package store_test

import (
	"context"
	"database/sql"
	"testing"

	"ones.local/backend/internal/importexportkit"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/importexportfixture"
	"ones.local/backend/internal/workitemkit"
)

func importExportServiceForTest(db *sql.DB, repo *store.Store) *importexportfixture.Service {
	workItems := workItemServiceForTest(repo)
	planningSvc := store.PlanningServiceForTest(repo)
	planningSvc.BindWorkItemWriter(workItems.Writer())
	execution := repo.ImportExportExecutionCollaborators()
	toPlanningActor := func(actor importexportkit.Actor) planningkit.Actor {
		return planningkit.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
	}
	execution.HasDateRuleDefaults = func(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (bool, error) {
		return planningSvc.HasCreateRecordDateRuleDefaultsTx(ctx, tx, toPlanningActor(actor), projectID)
	}
	execution.LockDateRuleMember = func(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor) error {
		return planningSvc.LockCreateRecordDateRuleMemberAccountTx(ctx, tx, toPlanningActor(actor))
	}
	execution.PrepareDateRulePlanner = func(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string, revision int64, typeID string) (importexportkit.DateRulePlanner, error) {
		planner, err := planningSvc.PrepareCreateRecordDateRulePlannerTx(ctx, tx, toPlanningActor(actor), projectID, revision, typeID)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, row importexportkit.CreateRecordInput) importexportkit.DateRulePlan {
			return planner(ctx, workitemkit.CreateWorkItemInput{
				TypeID:      row.TypeID,
				Title:       row.Title,
				Values:      row.Values,
				OwnerID:     row.OwnerID,
				AssigneeIDs: row.AssigneeIDs,
			})
		}, nil
	}
	return importexportfixture.New(db, store.ImportExportProjectCollaborators(workItems.Pipeline()), execution)
}

func importExportActorForTest(t *testing.T, principal store.Principal) importexportfixture.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	must(t, err)
	actor := importexportfixture.Actor{Subject: subject, RequestID: principal.RequestID}
	if principal.IsApplication() {
		bearer, err := principal.InstallationBearer()
		must(t, err)
		actor.Bearer = bearer
	}
	return actor
}
