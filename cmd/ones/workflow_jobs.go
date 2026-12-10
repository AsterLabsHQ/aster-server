package main

import (
	"context"
	"sync"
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
}

func startWorkflowJobs(parent context.Context, planning planningWorkflowWorker, crossSpace crossSpaceWorkflowWorker, definitions definitionWorkflowWorker, imports recordImportWorker, workItems workItemWorkflowWorker) func() {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	workers.Go(func() {
		runProjectRecordWorker(ctx, "cross-project plan reconciliation", planning.RunNextCrossProjectNodeStart)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "cross-space synchronization", crossSpace.RunNextCrossSpaceSync)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "project workflow upgrades", definitions.RunNextProjectWorkflowUpgrade)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "work item type reuse", definitions.RunNextWorkItemTypeReuse)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "record imports", imports.RunNextRecordImport)
	})
	workers.Go(func() {
		runProjectRecordWorker(ctx, "member node submissions", workItems.RunNextRecordNodeIntent)
	})
	return func() {
		cancel()
		workers.Wait()
	}
}
