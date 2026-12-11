package main

import (
	"context"
	"errors"
	"testing"
	"time"

	platformconfig "ones.local/backend/internal/platform/config"
)

type faultedAutomationWorker struct {
	found chan string
	fault chan struct{}
}

func (w faultedAutomationWorker) RunNextAutomation(context.Context) (bool, error) {
	select {
	case w.fault <- struct{}{}:
	default:
	}
	return false, errors.New("event queue database failure")
}

func (w faultedAutomationWorker) observe(ctx context.Context, name string) (bool, error) {
	select {
	case w.found <- name:
	case <-ctx.Done():
	}
	return false, nil
}

func (w faultedAutomationWorker) RunNextDeadlineAutomation(ctx context.Context, _ time.Time) (bool, error) {
	return w.observe(ctx, "deadline")
}

func (w faultedAutomationWorker) RunNextRecurringDeadlineAutomation(ctx context.Context, _ time.Time) (bool, error) {
	return w.observe(ctx, "recurring")
}

func (w faultedAutomationWorker) RunNextDwellAutomation(ctx context.Context, _ time.Time) (bool, error) {
	return w.observe(ctx, "dwell")
}

func (w faultedAutomationWorker) RunNextAutomationCollection(ctx context.Context, _ time.Time) (bool, error) {
	return w.observe(ctx, "collection")
}

func (w faultedAutomationWorker) RunNextMetricDigestAutomation(ctx context.Context, _ time.Time) (bool, error) {
	return w.observe(ctx, "digest")
}

func TestAutomationWorkerEventFaultDoesNotDelayFiveQueues(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	worker := faultedAutomationWorker{found: make(chan string, 5), fault: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runAutomation(ctx, worker, platformconfig.WorkerConfig{PollInterval: time.Hour})
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-worker.fault:
	case <-ctx.Done():
		t.Fatal("faulted queue did not start")
	}
	seen := make(map[string]bool)
	for len(seen) < 5 {
		select {
		case queue := <-worker.found:
			seen[queue] = true
		case <-ctx.Done():
			t.Fatalf("event queue backoff blocked scheduled queues: %v", seen)
		}
	}
}
