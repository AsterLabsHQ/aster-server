package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"ones.local/backend/internal/platform/telemetry"
)

func runProjectRecordWorker(ctx context.Context, name string, run func(context.Context) (bool, error)) {
	workerLabel := workflowWorkerMetricLabel(name)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		jobContext, cancel := context.WithTimeout(ctx, 10*time.Second)
		start := time.Now()
		spanCtx, span := telemetry.StartWorkerSpan(jobContext, workerLabel)
		worked, err := run(spanCtx)
		elapsed := time.Since(start)
		outcome := telemetry.NormalizeWorkerOutcome(worked, err)
		telemetry.FinishWorkerSpan(span, outcome, err)
		telemetry.RecordWorkerRun(spanCtx, workerLabel, elapsed, outcome)
		cancel()
		if err != nil && ctx.Err() == nil {
			telemetry.RecordWorkerRetry(spanCtx, workerLabel, outcome)
			attrs := []slog.Attr{
				slog.String("operation", name),
				slog.String("error_type", fmt.Sprintf("%T", err)),
			}
			attrs = append(attrs, telemetry.TraceLogAttrs(spanCtx)...)
			slog.LogAttrs(spanCtx, slog.LevelWarn, "Project record worker failed", attrs...)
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

func workflowWorkerMetricLabel(name string) string {
	switch name {
	case "cross-project plan reconciliation":
		return "workflow.cross_project_plan"
	case "cross-space synchronization":
		return "workflow.cross_space_sync"
	case "project workflow upgrades":
		return "workflow.project_upgrade"
	case "work item type reuse":
		return "workflow.work_item_type_reuse"
	case "record imports":
		return "workflow.record_import"
	case "member node submissions":
		return "workflow.record_node_intent"
	default:
		normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), " ", "_")
		return telemetry.SanitizeLabel("workflow."+normalized, "workflow.unknown")
	}
}
