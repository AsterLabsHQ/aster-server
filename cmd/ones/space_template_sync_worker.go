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

func runSpaceTemplateSync(data *store.Store) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
		advanced, err := data.RunNextSpaceTemplateSync(attempt)
		cancel()
		if err == nil && advanced {
			continue
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("space template sync failed", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return nil
}
