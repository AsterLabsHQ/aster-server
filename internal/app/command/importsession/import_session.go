package importsession

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/contracts/importexportcontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/workitem"
	kernelevents "ones.local/backend/internal/kernel/events"
	platformdb "ones.local/backend/internal/platform/db"
)

func planningActorFromImportExport(actor importexportcontract.Actor) planningcontract.Actor {
	return planningcontract.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}
}

func workItemCreateInputFromImportExport(input importexportcontract.CreateRecordInput) workitemcontract.CreateWorkItemInput {
	return workitemcontract.CreateWorkItemInput{
		TypeID:      input.TypeID,
		Title:       input.Title,
		Values:      input.Values,
		OwnerID:     input.OwnerID,
		AssigneeIDs: input.AssigneeIDs,
	}
}

// New connects queued import execution to the work-item creation command,
// cross-project date-rule planning and project event publication.
func New(tx *platformdb.TxManager, workItems *workitem.Service, plans *planning.Service,
	events workitemcontract.ProjectEventWriter, notifications notificationcontract.Writer,
) *importexport.Service {
	plans.BindWorkItemWriter(workItems.Writer())
	collaborators := workItems.ImportExportProjectCollaborators()
	execution := importexportcontract.ExecutionCollaborators{
		BindNotificationWriter: func(ctx context.Context) context.Context {
			return notificationcontract.WithWriter(ctx, notifications)
		},
		LockTenantDirectory:        workitem.LockImportExportTenantDirectoryTx,
		ProjectWriteRevision:       workitem.ImportExportProjectWriteRevisionTx,
		SharedProjectWriteRevision: workitem.ImportExportSharedProjectWriteRevisionTx,
		AllowsSharedCreation:       workitem.ImportExportAllowsSharedCreationTx,
		LoadWriteAccess:            workItems.ImportExportWriteAccessTx,
		LockCreationProjects:       workitem.LockImportExportCreationProjectsTx,
		SnapshotApplicationAuthorization: func(ctx context.Context, tx *sql.Tx, actor importexportcontract.Actor, projectID string) (importexportcontract.ApplicationAuthorization, error) {
			return importexport.SnapshotApplicationAuthorizationTx(ctx, tx, actor, projectID, workitem.ImportExportApplicationScopesTx)
		},
		BindApplicationDiscovery:           importexport.BindApplicationDiscoveryTx,
		LockApplicationInstallation:        importexport.LockApplicationInstallationTx,
		RequireApplicationExecutionSession: importexport.RequireApplicationExecutionSession,
		LockBatchErrorProjectScope:         importexport.LockBatchErrorProjectScopeTx,
		AppendCompleted: func(ctx context.Context, tx *sql.Tx, actor importexportcontract.Actor, projectID string, completion importexportcontract.Completion) error {
			writeActor := workitemcontract.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
			resource := workitemcontract.ProjectEventResource{Type: "record_import", ID: completion.ImportID}
			return events.AppendProjectEvent(ctx, tx, writeActor, projectID, kernelevents.RecordImportCompletedEvent, resource, completion)
		},
	}
	execution.HasDateRuleDefaults = func(ctx context.Context, sqlTx *sql.Tx, actor importexportcontract.Actor, projectID string) (bool, error) {
		return plans.HasCreateRecordDateRuleDefaultsTx(ctx, sqlTx, planningActorFromImportExport(actor), projectID)
	}
	execution.LockDateRuleMember = func(ctx context.Context, sqlTx *sql.Tx, actor importexportcontract.Actor) error {
		return plans.LockCreateRecordDateRuleMemberAccountTx(ctx, sqlTx, planningActorFromImportExport(actor))
	}
	execution.PrepareDateRulePlanner = func(ctx context.Context, sqlTx *sql.Tx, actor importexportcontract.Actor, projectID string, revision int64, typeID string) (importexportcontract.DateRulePlanner, error) {
		planner, err := plans.PrepareCreateRecordDateRulePlannerTx(ctx, sqlTx, planningActorFromImportExport(actor), projectID, revision, typeID)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, row importexportcontract.CreateRecordInput) importexportcontract.DateRulePlan {
			return planner(ctx, workItemCreateInputFromImportExport(row))
		}, nil
	}
	collaborators.Execution = execution
	return importexport.NewService(tx, collaborators)
}
