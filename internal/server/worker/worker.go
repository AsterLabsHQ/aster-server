// Package worker coordinates the background processes of the server.
package worker

import (
	"context"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// ErrDrainTimeout means callers must leave the pool open for in-flight jobs.
var ErrDrainTimeout = errors.New("worker drain timed out with work still in flight")

func workerRunnerConfig(cfg conf.WorkerConfig) jobrunner.RunnerConfig {
	return jobrunner.RunnerConfig{
		AttemptTimeout: cfg.AttemptTimeout, PollInterval: cfg.PollInterval, ShutdownTimeout: cfg.ShutdownTimeout,
	}
}

// startQueues applies the legacy handoff switch before any polling begins.
func startQueues(ctx context.Context, cfg conf.WorkerConfig, queues ...jobrunner.Queue) func() error {
	if len(cfg.DisabledQueues) != 0 {
		queues = slices.DeleteFunc(slices.Clone(queues), func(q jobrunner.Queue) bool {
			return slices.Contains(cfg.DisabledQueues, q.Name)
		})
	}
	config := workerRunnerConfig(cfg)
	if config.ShutdownTimeout == 0 {
		// Legacy ones budgets by role. In particular file_verify caps a
		// persisted upload's TTL at seven days, not the process grace period.
		config.ShutdownTimeout = jobrunner.ShutdownTimeout(config)
	}
	group := jobrunner.Start(ctx, config, queues...)
	return func() error {
		// The group enforces its own shutdown deadline even after ctx is canceled.
		if !group.Stop(context.Background()) {
			return ErrDrainTimeout
		}
		return nil
	}
}

// RunQueues keeps the old process alive even if all its queues have moved.
func RunQueues(ctx context.Context, cfg conf.WorkerConfig, queues ...jobrunner.Queue) error {
	stop := startQueues(ctx, cfg, queues...)
	<-ctx.Done()
	return stop()
}
