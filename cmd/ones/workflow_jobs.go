package main

import (
	"context"
	"time"

	platformconfig "ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/platform/jobs"
)

type planningWorkflowWorker interface {
	RunNextCrossProjectNodeStart(context.Context) (bool, error)
}

type workItemWorkflowWorker interface {
	RunNextRecordNodeIntent(context.Context) (bool, error)
}

type crossSpaceWorkflowWorker interface {
	RunNextCrossSpaceSync(context.Context) (bool, error)
}

type definitionWorkflowWorker interface {
	RunNextProjectWorkflowUpgrade(context.Context) (bool, error)
	RunNextWorkItemTypeReuse(context.Context) (bool, error)
}

type recordImportWorker interface {
	RunNextRecordImport(context.Context) (bool, error)
	CleanupExpiredRecordImports(context.Context) (int64, error)
}

type identityWorkflowWorker interface {
	CleanupExpiredMemberSessions(context.Context) (int64, error)
}

type attachmentWorkflowWorker interface {
	CleanupWorkItemAttachments(context.Context) (int64, error)
}

func workerRunnerConfig(cfg platformconfig.WorkerConfig) jobs.RunnerConfig {
	return jobs.RunnerConfig{
		AttemptTimeout: cfg.AttemptTimeout, PollInterval: cfg.PollInterval, ShutdownTimeout: cfg.ShutdownTimeout,
	}
}

func startWorkflowJobs(parent context.Context, cfg platformconfig.WorkerConfig, planning planningWorkflowWorker,
	crossSpace crossSpaceWorkflowWorker, definitions definitionWorkflowWorker, imports recordImportWorker,
	workItems workItemWorkflowWorker, identities identityWorkflowWorker, attachments attachmentWorkflowWorker,
) func() {
	group := jobs.Start(parent, workerRunnerConfig(cfg),
		jobs.Queue{Name: "cross_project_node_start", Run: planning.RunNextCrossProjectNodeStart},
		jobs.Queue{Name: "cross_space_sync", Run: crossSpace.RunNextCrossSpaceSync},
		jobs.Queue{Name: "workflow_upgrade", Run: definitions.RunNextProjectWorkflowUpgrade},
		jobs.Queue{Name: "work_item_type_reuse", Run: definitions.RunNextWorkItemTypeReuse},
		jobs.Queue{Name: "record_import", Run: imports.RunNextRecordImport},
		jobs.Queue{Name: "record_node_intent", Run: workItems.RunNextRecordNodeIntent},
		jobs.Periodic("record_import_expiry", time.Minute, imports.CleanupExpiredRecordImports),
		jobs.Periodic("member_session_expiry", time.Minute, identities.CleanupExpiredMemberSessions),
		jobs.Periodic("work_item_attachment_recycle", time.Minute, attachments.CleanupWorkItemAttachments),
	)
	return group.Stop
}
