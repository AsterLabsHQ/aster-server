package worker

import (
	"context"
	"time"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

var ProviderSet = wire.NewSet(wire.FieldsOf(new(conf.Config), "Worker"), NewWorkflowRunner)

// WorkflowRunner starts the configured queues and returns a function that drains them.
type WorkflowRunner func(context.Context) func() error

func NewWorkflowRunner(cfg conf.WorkerConfig, workers workflow.Workers) WorkflowRunner {
	return func(parent context.Context) func() error {
		return startQueues(parent, cfg,
			jobrunner.Queue{Name: "cross_project_node_start", Run: workers.Planning.RunNextCrossProjectNodeStart},
			jobrunner.Queue{Name: "cross_space_sync", Run: workers.CrossSpace.RunNextCrossSpaceSync},
			jobrunner.Queue{Name: "workflow_upgrade", Run: workers.Definition.RunNextProjectWorkflowUpgrade},
			jobrunner.Queue{Name: "work_item_type_reuse", Run: workers.Definition.RunNextWorkItemTypeReuse},
			jobrunner.Queue{Name: "invitation_roles", Run: workers.Definition.RunNextInvitationRoles},
			jobrunner.Queue{Name: "record_import", Run: workers.ImportExport.RunNextRecordImport},
			jobrunner.Queue{Name: "record_export", AttemptTimeout: importexport.RecordExportTimeout, Run: workers.Exports.RunNextRecordExport},
			jobrunner.Queue{Name: "record_batch", AttemptTimeout: 2 * time.Minute, Run: workers.Batches.RunNextRecordBatch},
			jobrunner.Queue{Name: "record_node_intent", Run: workers.NodeCompletion.RunNextRecordNodeIntent},
			jobrunner.Queue{Name: "work_item_status_spans", Run: workers.StatusSpans.RunNextStatusSpans},
			jobrunner.Periodic("record_import_expiry", time.Minute, workers.ImportExport.CleanupExpiredRecordImports),
			jobrunner.Periodic("record_export_expiry", time.Minute, workers.Exports.CleanupExpiredRecordExports),
			jobrunner.Periodic("record_batch_expiry", time.Minute, workers.Batches.CleanupExpiredRecordBatches),
			jobrunner.Periodic("comment_file_cleanup", time.Minute, workers.Batches.CleanupOrphanedCommentFiles),
			jobrunner.Periodic("member_session_expiry", time.Minute, workers.Identity.CleanupExpiredMemberSessions),
			jobrunner.Periodic("agent_run_expiry", 5*time.Second, workers.Agent.CleanupExpiredAgentRuns),
			jobrunner.Periodic("work_item_due_reminder", 15*time.Minute, workers.Reminders.NotifyDueWorkItems),
		)
	}
}
