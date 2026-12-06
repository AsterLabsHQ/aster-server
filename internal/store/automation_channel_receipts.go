package store

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/notificationkit"
)

type NotificationChannelDeliveryReceipt = notificationkit.NotificationChannelDeliveryReceipt

type automationRunChannelDelivery struct {
	runID   string
	receipt NotificationChannelDeliveryReceipt
}

func loadAutomationRunChannelDeliveries(ctx context.Context, tx *sql.Tx, tenantID, projectID string, items []automationkit.AutomationRun) error {
	if len(items) == 0 {
		return nil
	}
	runIDs := make([]string, 0, len(items))
	for _, run := range items {
		runIDs = append(runIDs, run.ID)
	}
	receipts, err := queryRows(ctx, tx, scanAutomationRunChannelDelivery, `SELECT run_id,id,channel_id,channel_kind,status,
		attempt_count,created_at,last_attempt_at,next_attempt_at,finished_at,COALESCE(failure_reason,''),COALESCE(last_status_code,0)
		FROM notification_channel_deliveries
		WHERE (tenant_id,project_id)=($1,$2) AND run_id=ANY($3::text[])`, tenantID, projectID, runIDs)
	if err != nil {
		return err
	}
	byRun := indexBy(receipts, func(delivery automationRunChannelDelivery) string { return delivery.runID })
	for i := range items {
		if delivery, ok := byRun[items[i].ID]; ok {
			items[i].ChannelDelivery = &delivery.receipt
		}
	}
	return nil
}

func scanAutomationRunChannelDelivery(row scanner) (automationRunChannelDelivery, error) {
	var delivery automationRunChannelDelivery
	receipt := &delivery.receipt
	var lastAttemptAt, nextAttemptAt, finishedAt sql.NullTime
	err := row.Scan(&delivery.runID, &receipt.ID, &receipt.ChannelID, &receipt.ChannelKind, &receipt.Status,
		&receipt.AttemptCount, &receipt.CreatedAt, &lastAttemptAt, &nextAttemptAt, &finishedAt, &receipt.FailureReason, &receipt.LastStatusCode)
	if err == nil {
		receipt.CreatedAt = receipt.CreatedAt.UTC()
		receipt.LastAttemptAt, receipt.NextAttemptAt, receipt.FinishedAt =
			optionalChannelTime(lastAttemptAt), optionalChannelTime(nextAttemptAt), optionalChannelTime(finishedAt)
	}
	return delivery, err
}

func optionalChannelTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	timestamp := value.Time.UTC()
	return &timestamp
}
