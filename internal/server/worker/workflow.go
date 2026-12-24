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
		queues := []jobrunner.Queue{
			{Name: "cross_project_node_start", Run: workers.Planning.RunNextCrossProjectNodeStart},
			{Name: "cross_space_sync", Run: workers.CrossSpace.RunNextCrossSpaceSync},
			{Name: "workflow_upgrade", Run: workers.Definition.RunNextProjectWorkflowUpgrade},
			{Name: "work_item_type_reuse", Run: workers.Definition.RunNextWorkItemTypeReuse},
			{Name: "record_import", Run: workers.ImportExport.RunNextRecordImport},
			{Name: "record_export", AttemptTimeout: importexport.RecordExportTimeout, Run: workers.Exports.RunNextRecordExport},
			{Name: "record_batch", AttemptTimeout: 2 * time.Minute, Run: workers.Batches.RunNextRecordBatch},
			{Name: "record_node_intent", Run: workers.NodeCompletion.RunNextRecordNodeIntent},
			jobrunner.Periodic("record_import_expiry", time.Minute, workers.ImportExport.CleanupExpiredRecordImports),
			jobrunner.Periodic("record_export_expiry", time.Minute, workers.Exports.CleanupExpiredRecordExports),
			jobrunner.Periodic("record_batch_expiry", time.Minute, workers.Batches.CleanupExpiredRecordBatches),
			jobrunner.Periodic("member_session_expiry", time.Minute, workers.Identity.CleanupExpiredMemberSessions),
			jobrunner.Periodic("agent_run_expiry", 5*time.Second, workers.Agent.CleanupExpiredAgentRuns),
		}
		if workers.StatusSpans != nil {
			queues = append(queues, jobrunner.Queue{
				Name:         "work_item_status_span_backfill",
				PollInterval: 5 * time.Second,
				Run:          workers.StatusSpans.RunNextStatusSpanBackfill,
			})
		}
		return startQueues(parent, cfg, queues...)
	}
}
