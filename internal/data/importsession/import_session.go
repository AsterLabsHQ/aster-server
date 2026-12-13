package importsession

import (
	"context"
	"database/sql"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func planningActorFromImportExport(actor importexportmodel.Actor) planningmodel.Actor {
	return planningmodel.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}
}

func workItemCreateInputFromImportExport(input importexportmodel.CreateRecordInput) workitemmodel.CreateWorkItemInput {
	return workitemmodel.CreateWorkItemInput{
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
	events workitemtx.ProjectEventWriter, notifications notificationtx.Writer,
) *importexport.Service {
	plans.BindWorkItemWriter(workItems.Writer())
	collaborators := workItems.ImportExportProjectCollaborators()
	execution := importexporttx.ExecutionCollaborators{
		BindNotificationWriter: func(ctx context.Context) context.Context {
			return notificationtx.WithWriter(ctx, notifications)
		},
		LockTenantDirectory:        workitem.LockImportExportTenantDirectoryTx,
		ProjectWriteRevision:       workitem.ImportExportProjectWriteRevisionTx,
		SharedProjectWriteRevision: workitem.ImportExportSharedProjectWriteRevisionTx,
		AllowsSharedCreation:       workitem.ImportExportAllowsSharedCreationTx,
		LoadWriteAccess:            workItems.ImportExportWriteAccessTx,
		LockCreationProjects:       workitem.LockImportExportCreationProjectsTx,
		SnapshotApplicationAuthorization: func(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string) (importexportmodel.ApplicationAuthorization, error) {
			return importexport.SnapshotApplicationAuthorizationTx(ctx, tx, actor, projectID, workitem.ImportExportApplicationScopesTx)
		},
		BindApplicationDiscovery:           importexport.BindApplicationDiscoveryTx,
		LockApplicationInstallation:        importexport.LockApplicationInstallationTx,
		RequireApplicationExecutionSession: importexport.RequireApplicationExecutionSession,
		LockBatchErrorProjectScope:         importexport.LockBatchErrorProjectScopeTx,
		AppendCompleted: func(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string, completion importexportmodel.Completion) error {
			writeActor := workitemmodel.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
			resource := workitemmodel.ProjectEventResource{Type: "record_import", ID: completion.ImportID}
			return events.AppendProjectEvent(ctx, tx, writeActor, projectID, eventmodel.RecordImportCompletedEvent, resource, completion)
		},
	}
	execution.HasDateRuleDefaults = func(ctx context.Context, sqlTx *sql.Tx, actor importexportmodel.Actor, projectID string) (bool, error) {
		return plans.HasCreateRecordDateRuleDefaultsTx(ctx, sqlTx, planningActorFromImportExport(actor), projectID)
	}
	execution.LockDateRuleMember = func(ctx context.Context, sqlTx *sql.Tx, actor importexportmodel.Actor) error {
		return plans.LockCreateRecordDateRuleMemberAccountTx(ctx, sqlTx, planningActorFromImportExport(actor))
	}
	execution.PrepareDateRulePlanner = func(ctx context.Context, sqlTx *sql.Tx, actor importexportmodel.Actor, projectID string, revision int64, typeID string) (importexportmodel.DateRulePlanner, error) {
		planner, err := plans.PrepareCreateRecordDateRulePlannerTx(ctx, sqlTx, planningActorFromImportExport(actor), projectID, revision, typeID)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, row importexportmodel.CreateRecordInput) importexportmodel.DateRulePlan {
			return planner(ctx, workItemCreateInputFromImportExport(row))
		}, nil
	}
	collaborators.Execution = execution
	return importexport.NewService(tx, collaborators)
}
