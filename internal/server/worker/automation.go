package worker

import (
	"context"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

type automationWorker interface {
	RunNextAutomation(context.Context) (bool, error)
	RunNextDeadlineAutomation(context.Context, time.Time) (bool, error)
	RunNextRecurringDeadlineAutomation(context.Context, time.Time) (bool, error)
	RunNextDwellAutomation(context.Context, time.Time) (bool, error)
	RunNextAutomationCollection(context.Context, time.Time) (bool, error)
	RunNextMetricDigestAutomation(context.Context, time.Time) (bool, error)
}

// RunAutomation polls each automation queue independently.
func RunAutomation(ctx context.Context, data automationWorker, cfg conf.WorkerConfig) error {
	return RunQueues(ctx, cfg,
		jobrunner.Queue{Name: "automation_event", Run: data.RunNextAutomation},
		jobrunner.Queue{Name: "automation_deadline", Run: timedAutomation(data.RunNextDeadlineAutomation)},
		jobrunner.Queue{Name: "automation_recurring_deadline", Run: timedAutomation(data.RunNextRecurringDeadlineAutomation)},
		jobrunner.Queue{Name: "automation_dwell", Run: timedAutomation(data.RunNextDwellAutomation)},
		jobrunner.Queue{Name: "automation_collection", Run: timedAutomation(data.RunNextAutomationCollection)},
		jobrunner.Queue{Name: "automation_metric_digest", Run: timedAutomation(data.RunNextMetricDigestAutomation)},
	)
}

func timedAutomation(run func(context.Context, time.Time) (bool, error)) func(context.Context) (bool, error) {
	return func(attempt context.Context) (bool, error) { return run(attempt, time.Now()) }
}
