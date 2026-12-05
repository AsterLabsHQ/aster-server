package main

import (
	"context"
	"testing"
	"time"

	platformconfig "ones.local/backend/internal/platform/config"
)

func TestWorkflowJobsMode(t *testing.T) {
	for _, test := range []struct {
		value   string
		inline  bool
		invalid bool
	}{
		{"", true, false},
		{"inline", true, false},
		{"external", false, false},
		{"disabled", false, true},
	} {
		inline, err := platformconfig.ParseWorkflowJobsInline(test.value)
		if inline != test.inline || (err != nil) != test.invalid {
			t.Errorf("workflow job mode %q returned inline=%t, err=%v", test.value, inline, err)
		}
	}
}

type observedWorkflowJobs struct {
	started chan string
	stopped chan string
}

func (jobs observedWorkflowJobs) RunNextCrossProjectNodeStart(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "cross-project")
}

func (jobs observedWorkflowJobs) RunNextCrossSpaceSync(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "cross-space")
}

func (jobs observedWorkflowJobs) RunNextProjectWorkflowUpgrade(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "workflow-upgrade")
}

func (jobs observedWorkflowJobs) RunNextWorkItemTypeReuse(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "type-reuse")
}

func (jobs observedWorkflowJobs) RunNextRecordImport(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "record-import")
}

func (jobs observedWorkflowJobs) RunNextRecordNodeIntent(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "node-intent")
}

func (jobs observedWorkflowJobs) observe(ctx context.Context, name string) (bool, error) {
	jobs.started <- name
	<-ctx.Done()
	jobs.stopped <- name
	return false, ctx.Err()
}

func TestWorkflowJobsStopJoinsAllWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	jobs := observedWorkflowJobs{started: make(chan string, 6), stopped: make(chan string, 6)}
	stop := startWorkflowJobs(ctx, jobs)
	defer stop()
	started := map[string]bool{}
	for range 6 {
		select {
		case name := <-jobs.started:
			started[name] = true
		case <-ctx.Done():
			t.Fatal("timed out starting workflow workers")
		}
	}
	if !started["cross-project"] || !started["cross-space"] || !started["workflow-upgrade"] || !started["type-reuse"] || !started["record-import"] || !started["node-intent"] {
		t.Fatalf("unexpected workflow workers: %v", started)
	}

	stop()
	if len(jobs.stopped) != 6 {
		t.Fatal("stop returned before all workflow workers exited")
	}
}
