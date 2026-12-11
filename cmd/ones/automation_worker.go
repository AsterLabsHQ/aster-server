package main

import (
	"context"
	"time"

	platformconfig "ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/platform/jobs"
)

type automationWorker interface {
	RunNextAutomation(context.Context) (bool, error)
	RunNextDeadlineAutomation(context.Context, time.Time) (bool, error)
	RunNextRecurringDeadlineAutomation(context.Context, time.Time) (bool, error)
	RunNextDwellAutomation(context.Context, time.Time) (bool, error)
	RunNextAutomationCollection(context.Context, time.Time) (bool, error)
	RunNextMetricDigestAutomation(context.Context, time.Time) (bool, error)
}

func runAutomation(ctx context.Context, data automationWorker, cfg platformconfig.WorkerConfig) {
	group := jobs.Start(ctx, workerRunnerConfig(cfg),
		jobs.Queue{Name: "automation_event", Run: data.RunNextAutomation},
		jobs.Queue{Name: "automation_deadline", Run: timedAutomation(data.RunNextDeadlineAutomation)},
		jobs.Queue{Name: "automation_recurring_deadline", Run: timedAutomation(data.RunNextRecurringDeadlineAutomation)},
		jobs.Queue{Name: "automation_dwell", Run: timedAutomation(data.RunNextDwellAutomation)},
		jobs.Queue{Name: "automation_collection", Run: timedAutomation(data.RunNextAutomationCollection)},
		jobs.Queue{Name: "automation_metric_digest", Run: timedAutomation(data.RunNextMetricDigestAutomation)},
	)
	group.Wait()
}

func timedAutomation(run func(context.Context, time.Time) (bool, error)) func(context.Context) (bool, error) {
	return func(attempt context.Context) (bool, error) { return run(attempt, time.Now()) }
}
