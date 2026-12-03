package main

import (
	"context"
	"sync"
)

func workflowJobsRunInline(value string) (bool, error) {
	switch value {
	case "", "inline":
		return true, nil
	case "external":
		return false, nil
	default:
		return false, operatorInputError("ONES_WORKFLOW_JOBS must be inline or external")
	}
}

type workflowJobRepository interface {
	RunNextCrossProjectNodeStart(context.Context) (bool, error)
	RunNextCrossSpaceSync(context.Context) (bool, error)
	RunNextProjectWorkflowUpgrade(context.Context) (bool, error)
	RunNextWorkItemTypeReuse(context.Context) (bool, error)
	RunNextRecordImport(context.Context) (bool, error)
	RunNextRecordNodeIntent(context.Context) (bool, error)
}

func startWorkflowJobs(parent context.Context, jobs workflowJobRepository) func() {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	workers.Go(func() {
		runProjectRecordWorker(ctx, "cross-project plan reconciliation", jobs.RunNextCrossProjectNodeStart)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "cross-space synchronization", jobs.RunNextCrossSpaceSync)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "project workflow upgrades", jobs.RunNextProjectWorkflowUpgrade)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "work item type reuse", jobs.RunNextWorkItemTypeReuse)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "record imports", jobs.RunNextRecordImport)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "member node submissions", jobs.RunNextRecordNodeIntent)
	})
	return func() {
		cancel()
		workers.Wait()
	}
}
