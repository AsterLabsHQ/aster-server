package importsession

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/importexportkit"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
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

// New connects queued import execution to the work-item creation command,
// cross-project date-rule planning and project event publication.
func New(tx *platformdb.TxManager, workItems *workitem.Service, plans *planning.Service,
	events workitemkit.ProjectEventWriter, notifications notificationkit.Writer,
) *importexport.Service {
	plans.BindWorkItemWriter(workItems.Writer())
	collaborators := workItems.ImportExportProjectCollaborators()
	execution := importexportkit.ExecutionCollaborators{
		BindNotificationWriter: func(ctx context.Context) context.Context {
			return notificationkit.WithWriter(ctx, notifications)
		},
		LockTenantDirectory:        workitem.LockImportExportTenantDirectoryTx,
		ProjectWriteRevision:       workitem.ImportExportProjectWriteRevisionTx,
		SharedProjectWriteRevision: workitem.ImportExportSharedProjectWriteRevisionTx,
		AllowsSharedCreation:       workitem.ImportExportAllowsSharedCreationTx,
		LoadWriteAccess:            workItems.ImportExportWriteAccessTx,
		LockCreationProjects:       workitem.LockImportExportCreationProjectsTx,
		SnapshotApplicationAuthorization: func(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (importexportkit.ApplicationAuthorization, error) {
			return importexport.SnapshotApplicationAuthorizationTx(ctx, tx, actor, projectID, workitem.ImportExportApplicationScopesTx)
		},
		BindApplicationDiscovery:           importexport.BindApplicationDiscoveryTx,
		LockApplicationInstallation:        importexport.LockApplicationInstallationTx,
		RequireApplicationExecutionSession: importexport.RequireApplicationExecutionSession,
		LockBatchErrorProjectScope:         importexport.LockBatchErrorProjectScopeTx,
		AppendCompleted: func(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string, completion importexportkit.Completion) error {
			writeActor := workitemkit.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
			resource := workitemkit.ProjectEventResource{Type: "record_import", ID: completion.ImportID}
			return events.AppendProjectEvent(ctx, tx, writeActor, projectID, eventkit.RecordImportCompletedEvent, resource, completion)
		},
	}
	execution.HasDateRuleDefaults = func(ctx context.Context, sqlTx *sql.Tx, actor importexportkit.Actor, projectID string) (bool, error) {
		return plans.HasCreateRecordDateRuleDefaultsTx(ctx, sqlTx, planningActorFromImportExport(actor), projectID)
	}
	execution.LockDateRuleMember = func(ctx context.Context, sqlTx *sql.Tx, actor importexportkit.Actor) error {
		return plans.LockCreateRecordDateRuleMemberAccountTx(ctx, sqlTx, planningActorFromImportExport(actor))
	}
	execution.PrepareDateRulePlanner = func(ctx context.Context, sqlTx *sql.Tx, actor importexportkit.Actor, projectID string, revision int64, typeID string) (importexportkit.DateRulePlanner, error) {
		planner, err := plans.PrepareCreateRecordDateRulePlannerTx(ctx, sqlTx, planningActorFromImportExport(actor), projectID, revision, typeID)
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
