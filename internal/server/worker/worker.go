// Package worker coordinates the background processes of the server.
package worker

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

func workerRunnerConfig(cfg conf.WorkerConfig) jobrunner.RunnerConfig {
	return jobrunner.RunnerConfig{
		AttemptTimeout: cfg.AttemptTimeout, PollInterval: cfg.PollInterval, ShutdownTimeout: cfg.ShutdownTimeout,
	}
}

// RunQueues waits until intake has stopped and the queues have drained.
func RunQueues(ctx context.Context, cfg conf.WorkerConfig, queues ...jobrunner.Queue) {
	jobrunner.Start(ctx, workerRunnerConfig(cfg), queues...).Wait()
}
