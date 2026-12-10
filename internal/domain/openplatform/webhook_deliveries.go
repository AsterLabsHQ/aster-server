package openplatform

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

type WebhookDelivery struct {
	ID             string     `json:"id"`
	EventID        string     `json:"eventId"`
	EventType      string     `json:"eventType"`
	Status         string     `json:"status"`
	AttemptCount   int        `json:"attemptCount"`
	CreatedAt      time.Time  `json:"createdAt"`
	OccurredAt     time.Time  `json:"occurredAt"`
	NextAttemptAt  *time.Time `json:"nextAttemptAt,omitempty"`
	LastAttemptAt  *time.Time `json:"lastAttemptAt,omitempty"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
	LastStatusCode int        `json:"lastStatusCode,omitempty"`
	FailureReason  string     `json:"failureReason,omitempty"`
}

type WebhookDeliveryQuery struct {
	Limit  int
	Cursor string
}

type WebhookDeliveryPage struct {
	Items      []WebhookDelivery `json:"items"`
	NextCursor string            `json:"nextCursor,omitempty"`
}

const webhookDeliveryColumns = `d.id, d.event_id, d.event_type, d.status, d.attempt_count, d.created_at, d.occurred_at,
	d.next_attempt_at, d.last_attempt_at, d.finished_at, COALESCE(d.last_status_code, 0), d.failure_reason`

// crossSpaceDeliveryMemberAccessSQL enforces the same two-endpoint project membership
// boundary as event_subscription_feed.go when a member inspects or replays deliveries.
const crossSpaceDeliveryMemberAccessSQL = `(d.event_type NOT IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked') OR $5::boolean OR EXISTS (
	SELECT 1 FROM project_members source_member JOIN project_members target_member
	ON (target_member.tenant_id, target_member.member_id) = (source_member.tenant_id, source_member.member_id)
	WHERE (source_member.tenant_id, source_member.member_id, source_member.project_id) =
		(d.tenant_id, $6, d.payload #>> '{data,sourceProjectId}')
	AND target_member.project_id = d.payload #>> '{data,targetProjectId}'))`

// d is the queued projection, while s supplies its scoped project. The source outbox row retains emit-time suppression.
const webhookDeliveryCustomerPayloadSQL = `CASE WHEN EXISTS (SELECT 1 FROM event_outbox o
	WHERE (o.tenant_id, o.project_id, o.event_id, o.position, o.event_type)
	= (d.tenant_id, s.project_id, d.event_id, d.outbox_position, d.event_type) AND o.customer_visible
	AND (d.event_type NOT IN ` + customerSnapshotRequiredEventTypesSQL + ` OR (
		o.customer_payload->'event_id' = to_jsonb(d.event_id) AND d.payload->'event_id' = to_jsonb(d.event_id)
		AND d.payload->'resource' = o.customer_payload->'resource' AND d.payload->'data' = o.customer_payload->'data')))
	THEN subscription_customer_event(d.tenant_id, s.project_id, d.event_type, d.payload, s.installation_id) END`

type webhookDeliveryRow struct {
	WebhookDelivery
	position int64
}

func scanWebhookDelivery(row platformdb.RowScanner) (webhookDeliveryRow, error) {
	var item webhookDeliveryRow
	err := row.Scan(&item.ID, &item.EventID, &item.EventType, &item.Status, &item.AttemptCount, &item.CreatedAt, &item.OccurredAt,
		&item.NextAttemptAt, &item.LastAttemptAt, &item.FinishedAt, &item.LastStatusCode, &item.FailureReason, &item.position)
	item.CreatedAt, item.OccurredAt = item.CreatedAt.UTC(), item.OccurredAt.UTC()
	for _, value := range []*time.Time{item.NextAttemptAt, item.LastAttemptAt, item.FinishedAt} {
		if value != nil {
			*value = value.UTC()
		}
	}
	return item, err
}

func webhookDeliveryCursor(cursor string, row eventSubscriptionRow) (int64, error) {
	if cursor == "" {
		return 0, nil
	}
	invalidCursor := errs.Invalid("invalid_cursor", "Webhook 投递分页标识无效")
	if len(cursor) != base64.RawURLEncoding.EncodedLen(eventCursorV2Size) {
		return 0, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return 0, invalidCursor
	}
	position, err := openSubscriptionPosition(row, raw, webhookDeliveryCursorDomain)
	if err != nil {
		return 0, err
	}
	if position < 1 {
		return 0, invalidCursor
	}
	return position, nil
}

func (s *Service) WebhookDeliveries(ctx context.Context, actor EventActor, subscriptionID string, q WebhookDeliveryQuery) (WebhookDeliveryPage, error) {
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.Limit < 1 || q.Limit > 100 {
		return WebhookDeliveryPage{}, errs.Invalid("invalid_limit", "每页投递记录须为 1 至 100")
	}
	var page WebhookDeliveryPage
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		subscription, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, eventSubscriptionManagePermission, false)
		if err != nil {
			return err
		}
		if actor.Subject.Kind() == authz.Installation {
			if err := requireActiveEventSubscription(subscription); err != nil {
				return err
			}
		}
		position, err := webhookDeliveryCursor(q.Cursor, subscription)
		if err != nil {
			return err
		}
		isInstallation := actor.Subject.Kind() == authz.Installation
		memberID := ""
		if !isInstallation {
			memberID = actor.Subject.MemberID()
		}
		rawRows, err := tx.QueryContext(ctx, `SELECT `+webhookDeliveryColumns+`, d.outbox_position
			FROM event_webhook_deliveries d JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
			WHERE d.tenant_id = $1 AND d.subscription_id = $2 AND ($3::bigint = 0 OR d.outbox_position < $3)
			AND (`+webhookDeliveryCustomerPayloadSQL+`) IS NOT NULL
			AND `+crossSpaceDeliveryMemberAccessSQL+`
			ORDER BY d.outbox_position DESC LIMIT $4`, actor.Subject.TenantID(), subscriptionID, position, q.Limit+1, isInstallation, memberID)
		if err != nil {
			return err
		}
		rows, err := platformdb.ScanRows(rawRows, scanWebhookDelivery)
		if err != nil {
			return err
		}
		page.Items = make([]WebhookDelivery, 0, min(q.Limit, len(rows)))
		if len(rows) > q.Limit {
			rows = rows[:q.Limit]
			page.NextCursor, err = sealSubscriptionPosition(subscription, rows[len(rows)-1].position, webhookDeliveryCursorDomain)
			if err != nil {
				return err
			}
		}
		for _, row := range rows {
			page.Items = append(page.Items, row.WebhookDelivery)
		}
		return nil
	})
	if err != nil {
		return WebhookDeliveryPage{}, err
	}
	return page, nil
}

func (s *Service) ReplayWebhookDelivery(ctx context.Context, actor EventActor, subscriptionID, deliveryID string) (WebhookDelivery, error) {
	var delivery WebhookDelivery
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		subscription, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, webhookDeliveryReplayPermission, true)
		if err != nil {
			return err
		}
		notReplayable := errs.Conflict("webhook_delivery_not_replayable", "只有有效 Webhook 订阅最近七天的失败投递可以重放")
		if subscription.Status != eventSubscriptionActive || len(subscription.SigningSeed) == 0 {
			return notReplayable
		}
		if err := activeEventSubscriptionGrant(ctx, tx, subscription, false); err != nil {
			return err
		}
		tenantID := actor.Subject.TenantID()
		isInstallation := actor.Subject.Kind() == authz.Installation
		memberID := ""
		if !isInstallation {
			memberID = actor.Subject.MemberID()
		}
		item, err := scanWebhookDelivery(tx.QueryRowContext(ctx, `UPDATE event_webhook_deliveries d
			SET status = 'pending', next_attempt_at = clock_timestamp(), finished_at = NULL, deadline_at = NULL,
				cycle_attempts = 0, last_status_code = NULL, failure_reason = ''
			FROM event_subscriptions s
			WHERE d.tenant_id = $1 AND d.subscription_id = $2 AND d.id = $3 AND d.status = 'failed'
			AND (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id) AND (`+webhookDeliveryCustomerPayloadSQL+`) IS NOT NULL
			AND (d.event_type NOT IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked') OR $4::boolean OR EXISTS (
				SELECT 1 FROM project_members source_member JOIN project_members target_member
				ON (target_member.tenant_id, target_member.member_id) = (source_member.tenant_id, source_member.member_id)
				WHERE (source_member.tenant_id, source_member.member_id, source_member.project_id) =
					(d.tenant_id, $5, d.payload #>> '{data,sourceProjectId}')
				AND target_member.project_id = d.payload #>> '{data,targetProjectId}'))
			AND d.finished_at >= clock_timestamp() - interval '7 days'
			RETURNING `+webhookDeliveryColumns+`, d.outbox_position`, tenantID, subscriptionID, deliveryID, isInstallation, memberID))
		if errors.Is(err, sql.ErrNoRows) {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event_webhook_deliveries
				d JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
				WHERE d.tenant_id = $1 AND d.subscription_id = $2 AND d.id = $3
				AND (`+webhookDeliveryCustomerPayloadSQL+`) IS NOT NULL
				AND (d.event_type NOT IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked') OR $4::boolean OR EXISTS (
					SELECT 1 FROM project_members source_member JOIN project_members target_member
					ON (target_member.tenant_id, target_member.member_id) = (source_member.tenant_id, source_member.member_id)
					WHERE (source_member.tenant_id, source_member.member_id, source_member.project_id) =
						(d.tenant_id, $5, d.payload #>> '{data,sourceProjectId}')
					AND target_member.project_id = d.payload #>> '{data,targetProjectId}')))`,
				tenantID, subscriptionID, deliveryID, isInstallation, memberID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return errs.Concealed("webhook_delivery_not_found", "Webhook 投递不存在或无法访问")
			}
			return notReplayable
		}
		if err != nil {
			return err
		}
		delivery = item.WebhookDelivery
		return nil
	})
	if err != nil {
		return WebhookDelivery{}, err
	}
	return delivery, nil
}
