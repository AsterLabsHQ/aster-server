package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ones.local/backend/internal/domain/automation"
	platformconfig "ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/platform/telemetry"
)

func runAutomation(data *automation.Service, workerCfg platformconfig.WorkerConfig) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	attemptTimeout := workerCfg.AttemptTimeout
	if attemptTimeout <= 0 {
		attemptTimeout = 15 * time.Second
	}
	pollInterval := workerCfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = time.Second
	}
	queues := []struct {
		name string
		run  func(context.Context) (bool, error)
	}{
		{"event", data.RunNextAutomation},
		{"deadline", func(attempt context.Context) (bool, error) {
			return data.RunNextDeadlineAutomation(attempt, time.Now())
		}},
		{"recurring_deadline", func(attempt context.Context) (bool, error) {
			return data.RunNextRecurringDeadlineAutomation(attempt, time.Now())
		}},
		{"dwell", func(attempt context.Context) (bool, error) {
			return data.RunNextDwellAutomation(attempt, time.Now())
		}},
		{"collection", func(attempt context.Context) (bool, error) {
			return data.RunNextAutomationCollection(attempt, time.Now())
		}},
		{"metric_digest", func(attempt context.Context) (bool, error) {
			return data.RunNextMetricDigestAutomation(attempt, time.Now())
		}},
	}
	for ctx.Err() == nil {
		progressed, failed := false, false
		for _, queue := range queues {
			if ctx.Err() != nil {
				break
			}
			workerName := "automation." + queue.name
			attempt, cancel := context.WithTimeout(ctx, attemptTimeout)
			start := time.Now()
			attemptCtx, span := telemetry.StartWorkerSpan(attempt, workerName)
			advanced, err := queue.run(attemptCtx)
			elapsed := time.Since(start)
			outcome := telemetry.NormalizeWorkerOutcome(advanced, err)
			telemetry.FinishWorkerSpan(span, outcome, err)
			telemetry.RecordWorkerRun(attemptCtx, workerName, elapsed, outcome)
			cancel()
			progressed = progressed || advanced
			failed = failed || err != nil
			if err != nil && ctx.Err() == nil {
				telemetry.RecordWorkerRetry(attemptCtx, workerName, outcome)
				attrs := []slog.Attr{
					slog.String("queue", queue.name),
					slog.String("error_type", fmt.Sprintf("%T", err)),
				}
				attrs = append(attrs, telemetry.TraceLogAttrs(attemptCtx)...)
				slog.LogAttrs(attemptCtx, slog.LevelError, "automation queue failed", attrs...)
			}
		}
		if progressed && !failed {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(pollInterval):
		}
	}
	return nil
}
