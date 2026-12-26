// Package workflow describes the jobs shared by inline and standalone runners.
package workflow

import "context"

type Planning interface {
	RunNextCrossProjectNodeStart(context.Context) (bool, error)
}

type NodeCompletion interface {
	RunNextRecordNodeIntent(context.Context) (bool, error)
}

type CrossSpace interface {
	RunNextCrossSpaceSync(context.Context) (bool, error)
}

type Definition interface {
	RunNextProjectWorkflowUpgrade(context.Context) (bool, error)
	RunNextWorkItemTypeReuse(context.Context) (bool, error)
	RunNextInvitationRoles(context.Context) (bool, error)
}

type ImportExport interface {
	RunNextRecordImport(context.Context) (bool, error)
	CleanupExpiredRecordImports(context.Context) (int64, error)
}

type Exports interface {
	RunNextRecordExport(context.Context) (bool, error)
	CleanupExpiredRecordExports(context.Context) (int64, error)
}

// Batches groups bulk changes and bounded work-item maintenance.
type Batches interface {
	RunNextRecordBatch(context.Context) (bool, error)
	CleanupExpiredRecordBatches(context.Context) (int64, error)
	CleanupOrphanedCommentFiles(context.Context) (int64, error)
}

// Reminders tells members about work that is due.
type Reminders interface {
	NotifyDueWorkItems(context.Context) (int64, error)
}

type Identity interface {
	CleanupExpiredMemberSessions(context.Context) (int64, error)
}

type Agent interface {
	CleanupExpiredAgentRuns(context.Context) (int64, error)
}

// StatusSpans keeps the time that work items spent in each status.
type StatusSpans interface {
	RunNextStatusSpans(context.Context) (bool, error)
}

type Workers struct {
	Agent          Agent
	Planning       Planning
	CrossSpace     CrossSpace
	Definition     Definition
	ImportExport   ImportExport
	Exports        Exports
	Batches        Batches
	NodeCompletion NodeCompletion
	Reminders      Reminders
	Identity       Identity
	StatusSpans    StatusSpans
}
