package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

func runProjectRecordWorker(ctx context.Context, name string, run func(context.Context) (bool, error)) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		jobContext, cancel := context.WithTimeout(ctx, 10*time.Second)
		worked, err := run(jobContext)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("Project record worker failed", "operation", name, "error_type", fmt.Sprintf("%T", err))
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
