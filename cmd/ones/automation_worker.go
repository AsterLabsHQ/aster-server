package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ones.local/backend/internal/store"
)

func runAutomation(data *store.Store) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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
			attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
			advanced, err := queue.run(attempt)
			cancel()
			progressed = progressed || advanced
			failed = failed || err != nil
			if err != nil && ctx.Err() == nil {
				slog.Error("automation queue failed", "queue", queue.name, "error_type", fmt.Sprintf("%T", err))
			}
		}
		if progressed && !failed {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return nil
}
