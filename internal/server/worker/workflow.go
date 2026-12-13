package worker

import (
	"context"
	"time"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

var ProviderSet = wire.NewSet(wire.FieldsOf(new(conf.Config), "Worker"), NewWorkflowRunner)

// WorkflowRunner starts the configured queues and returns a function that drains them.
type WorkflowRunner func(context.Context) func()

func NewWorkflowRunner(cfg conf.WorkerConfig, workers workflow.Workers) WorkflowRunner {
	return func(parent context.Context) func() {
		group := jobrunner.Start(parent, workerRunnerConfig(cfg),
			jobrunner.Queue{Name: "cross_project_node_start", Run: workers.Planning.RunNextCrossProjectNodeStart},
			jobrunner.Queue{Name: "cross_space_sync", Run: workers.CrossSpace.RunNextCrossSpaceSync},
			jobrunner.Queue{Name: "workflow_upgrade", Run: workers.Definition.RunNextProjectWorkflowUpgrade},
			jobrunner.Queue{Name: "work_item_type_reuse", Run: workers.Definition.RunNextWorkItemTypeReuse},
			jobrunner.Queue{Name: "record_import", Run: workers.ImportExport.RunNextRecordImport},
			jobrunner.Queue{Name: "record_node_intent", Run: workers.NodeCompletion.RunNextRecordNodeIntent},
			jobrunner.Periodic("record_import_expiry", time.Minute, workers.ImportExport.CleanupExpiredRecordImports),
			jobrunner.Periodic("member_session_expiry", time.Minute, workers.Identity.CleanupExpiredMemberSessions),
			jobrunner.Periodic("agent_run_expiry", 5*time.Second, workers.Agent.CleanupExpiredAgentRuns),
		)
		return group.Stop
	}
}
