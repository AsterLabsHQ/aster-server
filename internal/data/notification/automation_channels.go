package notification

import (
	"context"
	"database/sql"
	"errors"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// ProjectAutomationChannelTx finds the current enabled channel in the project's space.
func ProjectAutomationChannelTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string, lock bool) (notificationmodel.ChannelDelivery, error) {
	unavailable := func() error {
		return errs.Invalid("automation_notification_channel_unavailable", "请选择项目所属空间内已启用的通知渠道")
	}
	if !notificationbiz.ValidNotificationChannelID(channelID) {
		return notificationmodel.ChannelDelivery{}, unavailable()
	}
	const query = `SELECT c.space_id,c.kind,c.generation FROM projects p
		JOIN notification_channels c ON (c.tenant_id,c.space_id)=(p.tenant_id,p.space_id)
		WHERE (p.tenant_id,p.id,c.id)=($1,$2,$3) AND project_scope_is_active(p.tenant_id,p.id)
			AND c.enabled AND c.deleted_at IS NULL`
	var row *sql.Row
	if lock {
		row = tx.QueryRowContext(ctx, query+` FOR SHARE OF c`, tenantID, projectID, channelID)
	} else {
		row = tx.QueryRowContext(ctx, query, tenantID, projectID, channelID)
	}
	channel := notificationmodel.ChannelDelivery{ChannelID: channelID}
	err := row.Scan(&channel.SpaceID, &channel.ChannelKind, &channel.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return notificationmodel.ChannelDelivery{}, unavailable()
	}
	return channel, err
}

func RequireMetricDigestMembersTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members []string) error {
	if len(members) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members member
		JOIN tenant_members roster ON (roster.tenant_id,roster.id)=(member.tenant_id,member.member_id)
		LEFT JOIN users account ON account.id=roster.user_id
		WHERE (member.tenant_id,member.project_id)=($1,$2) AND member.member_id=ANY($3::text[])
		AND roster.disabled_at IS NULL AND (roster.user_id IS NULL OR account.status='active')`, tenantID, projectID, members).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(members) {
		return errs.Invalid("metric_digest_recipient_unavailable", "度量摘要收件人须为当前项目的有效成员")
	}
	return nil
}

type automationChannelReceipt struct {
	runID   string
	receipt notificationmodel.NotificationChannelDeliveryReceipt
}

// LoadAutomationRunChannelDeliveriesTx attaches delivery receipts to the authorized run page.
func LoadAutomationRunChannelDeliveriesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, items []automationmodel.AutomationRun) error {
	if len(items) == 0 {
		return nil
	}
	runIDs := make([]string, len(items))
	for i, item := range items {
		runIDs[i] = item.ID
	}
	rows, err := tx.QueryContext(ctx, `SELECT run_id,id,channel_id,channel_kind,status,
		attempt_count,created_at,last_attempt_at,next_attempt_at,finished_at,COALESCE(failure_reason,''),COALESCE(last_status_code,0)
		FROM notification_channel_deliveries
		WHERE (tenant_id,project_id)=($1,$2) AND run_id=ANY($3::text[])`, tenantID, projectID, runIDs)
	if err != nil {
		return err
	}
	receipts, err := platformdb.ScanRows(rows, scanAutomationChannelReceipt)
	if err != nil {
		return err
	}
	byRun := make(map[string]*notificationmodel.NotificationChannelDeliveryReceipt, len(receipts))
	for _, delivery := range receipts {
		byRun[delivery.runID] = &delivery.receipt
	}
	for i := range items {
		if receipt, ok := byRun[items[i].ID]; ok {
			items[i].ChannelDelivery = receipt
			for j := range items[i].Steps {
				if (items[i].Steps[j].Kind == "send_channel_message" || items[i].Steps[j].Kind == "send_metric_digest") &&
					items[i].Steps[j].Status == "succeeded" {
					copy := *receipt
					items[i].Steps[j].ChannelDelivery = &copy
				}
			}
		}
	}
	return nil
}

func scanAutomationChannelReceipt(row platformdb.RowScanner) (automationChannelReceipt, error) {
	var delivery automationChannelReceipt
	receipt := &delivery.receipt
	var lastAttemptAt, nextAttemptAt, finishedAt sql.NullTime
	err := row.Scan(&delivery.runID, &receipt.ID, &receipt.ChannelID, &receipt.ChannelKind, &receipt.Status,
		&receipt.AttemptCount, &receipt.CreatedAt, &lastAttemptAt, &nextAttemptAt, &finishedAt, &receipt.FailureReason, &receipt.LastStatusCode)
	if err == nil {
		receipt.CreatedAt = receipt.CreatedAt.UTC()
		receipt.LastAttemptAt, receipt.NextAttemptAt, receipt.FinishedAt =
			automationChannelReceiptTime(lastAttemptAt), automationChannelReceiptTime(nextAttemptAt), automationChannelReceiptTime(finishedAt)
	}
	return delivery, err
}

func automationChannelReceiptTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	timestamp := value.Time.UTC()
	return &timestamp
}
