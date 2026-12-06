package openplatform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/webhook"
)

type WebhookJob struct {
	ID             string
	TenantID       string
	SubscriptionID string
	EndpointURL    string `json:"-"`
	LeaseToken     string `json:"-"`
	SigningSeed    []byte `json:"-"`
	Attempt        int
	Event          SubscriptionEvent
}

const webhookDue = `d.status IN ('pending', 'retrying', 'leased')
	AND COALESCE(d.next_attempt_at, d.lease_expires_at) <= statement_timestamp()`

const webhookDeliveryAuthorized = webhookSubscriptionAuthorized + ` AND (` + webhookDeliveryCustomerPayloadSQL + `) IS NOT NULL`

// Keep due rows and existing leases recoverable while either endpoint is in the project recycle bin.
const webhookDeliveryProjectScopesActive = `customer_event_project_scopes_active(d.tenant_id, s.project_id, d.event_type, d.payload)`

func (s *Service) LeaseWebhookDelivery(ctx context.Context) (*WebhookJob, error) {
	enqueueErr := s.EnqueueWebhookDeliveries(ctx)
	if err := s.ArchiveWebhookDeliveries(ctx); err != nil {
		return nil, errors.Join(enqueueErr, err)
	}
	job := WebhookJob{LeaseToken: uuid.NewString()}
	var payload []byte
	var projectID, eventID, eventType string
	err := s.tx.DB().QueryRowContext(ctx, `WITH due AS MATERIALIZED (
		SELECT d.tenant_id, d.subscription_id, d.id, s.endpoint_url, s.signing_seed, s.project_id,
			(`+webhookDeliveryCustomerPayloadSQL+`) AS customer_payload
		FROM event_webhook_deliveries d JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
		WHERE `+webhookDue+` AND `+webhookDeliveryAuthorized+`
		AND (d.deadline_at IS NULL OR d.deadline_at > statement_timestamp())
		ORDER BY d.outbox_position, d.id LIMIT 1 FOR UPDATE OF d SKIP LOCKED
	)
	UPDATE event_webhook_deliveries d SET status = 'leased', attempt_count = d.attempt_count + 1,
		cycle_attempts = d.cycle_attempts + 1, last_attempt_at = statement_timestamp(), next_attempt_at = NULL,
		lease_expires_at = statement_timestamp() + ($2::integer * interval '1 second'), lease_token = $1,
		deadline_at = COALESCE(d.deadline_at, statement_timestamp() + interval '24 hours')
	FROM due WHERE (due.tenant_id, due.subscription_id, due.id) = (d.tenant_id, d.subscription_id, d.id)
	RETURNING d.id, d.tenant_id, d.subscription_id, due.endpoint_url, due.signing_seed, d.attempt_count,
		due.project_id, d.event_id, d.event_type, due.customer_payload`,
		job.LeaseToken, int(webhook.DeliveryLeaseDuration/time.Second)).Scan(&job.ID, &job.TenantID, &job.SubscriptionID, &job.EndpointURL,
		&job.SigningSeed, &job.Attempt, &projectID, &eventID, &eventType, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, enqueueErr
	}
	if err != nil {
		return nil, errors.Join(enqueueErr, err)
	}
	job.Event, err = projectCustomerSubscriptionEvent(payload, job.TenantID, projectID, eventID, eventType)
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// ArchiveWebhookDeliveries settles expired or revoked jobs while retaining
// their history. Jobs in recycled projects remain recoverable.
func (s *Service) ArchiveWebhookDeliveries(ctx context.Context) error {
	_, err := s.tx.DB().ExecContext(ctx, `WITH stale AS MATERIALIZED (
		SELECT d.tenant_id, d.subscription_id, d.id, NOT (`+webhookDeliveryAuthorized+`) AS revoked
		FROM event_webhook_deliveries d JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
		WHERE `+webhookDue+` AND `+webhookDeliveryProjectScopesActive+`
		AND (d.deadline_at <= statement_timestamp() OR NOT (`+webhookDeliveryAuthorized+`))
		ORDER BY d.outbox_position, d.id LIMIT 100 FOR UPDATE OF d SKIP LOCKED
	)
	UPDATE event_webhook_deliveries d SET status = CASE WHEN stale.revoked THEN 'canceled' ELSE 'failed' END,
		failure_reason = CASE WHEN stale.revoked THEN 'authorization_revoked' ELSE 'retry_window_exhausted' END,
		finished_at = statement_timestamp(), next_attempt_at = NULL, lease_expires_at = NULL, lease_token = NULL
	FROM stale WHERE (stale.tenant_id, stale.subscription_id, stale.id) = (d.tenant_id, d.subscription_id, d.id)`)
	return err
}

const activeWebhookLease = `d.tenant_id = $1 AND d.subscription_id = $2 AND d.id = $3
	AND d.status = 'leased' AND d.lease_token = $4 AND d.lease_expires_at > statement_timestamp()`

func (s *Service) CheckWebhookDelivery(ctx context.Context, job WebhookJob) (bool, error) {
	payload, err := json.Marshal(job.Event)
	if err != nil {
		return false, err
	}
	var currentPayload []byte
	var projectID, eventID, eventType string
	// A still-visible event may have lost fields since it was leased. Compare the exact
	// public projection that the transport signs. Re-leasing builds a fresh body.
	err = s.tx.DB().QueryRowContext(ctx, `SELECT s.project_id, d.event_id, d.event_type, (`+webhookDeliveryCustomerPayloadSQL+`)
		FROM event_webhook_deliveries d
		JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
		WHERE `+activeWebhookLease+` AND `+webhookSubscriptionAuthorized,
		job.TenantID, job.SubscriptionID, job.ID, job.LeaseToken).Scan(&projectID, &eventID, &eventType, &currentPayload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || currentPayload == nil {
		return false, err
	}
	current, err := projectCustomerSubscriptionEvent(currentPayload, job.TenantID, projectID, eventID, eventType)
	if err != nil {
		return false, err
	}
	currentBody, err := json.Marshal(current)
	return bytes.Equal(payload, currentBody), err
}

func (s *Service) FinishWebhookDelivery(ctx context.Context, job WebhookJob, result webhook.DeliveryResult) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var authorized bool
		var now, deadline time.Time
		var attempts int
		err := tx.QueryRowContext(ctx, `SELECT `+webhookDeliveryAuthorized+`, statement_timestamp(), d.deadline_at, d.cycle_attempts
		FROM event_webhook_deliveries d JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
		WHERE `+activeWebhookLease+` AND `+webhookDeliveryProjectScopesActive+` FOR UPDATE OF d`,
			job.TenantID, job.SubscriptionID, job.ID, job.LeaseToken).
			Scan(&authorized, &now, &deadline, &attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		status, reason, next := webhook.DeliveryOutcome(result, authorized, now, deadline, attempts)
		var code any
		if result.StatusCode >= 100 && result.StatusCode <= 599 {
			code = result.StatusCode
		}
		if _, err := tx.ExecContext(ctx, `UPDATE event_webhook_deliveries SET status = $4, failure_reason = $5,
		next_attempt_at = $6, finished_at = CASE WHEN $6::timestamptz IS NULL THEN $7::timestamptz ELSE NULL END,
		last_status_code = $8, lease_token = NULL, lease_expires_at = NULL
		WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, job.TenantID, job.SubscriptionID, job.ID,
			status, reason, next, now, code); err != nil {
			return err
		}
		return nil
	})
}

type WebhookSender interface {
	Send(ctx context.Context, endpoint, deliveryID string, secret, payload []byte) (int, time.Duration, error)
}

// DeliverNextWebhook claims at most one job. The sender runs after the lease
// commit, outside a transaction.
func (s *Service) DeliverNextWebhook(ctx context.Context, sender WebhookSender, master []byte) (bool, error) {
	job, err := s.LeaseWebhookDelivery(ctx)
	if err != nil || job == nil {
		return false, err
	}
	return true, s.SendWebhookDelivery(ctx, sender, master, *job)
}

// SendWebhookDelivery rechecks the persisted authorization and payload right
// before signing and sending a claimed delivery.
func (s *Service) SendWebhookDelivery(ctx context.Context, sender WebhookSender, master []byte, job WebhookJob) error {
	allowed, err := s.CheckWebhookDelivery(ctx, job)
	if err != nil || !allowed {
		return err
	}
	if len(job.SigningSeed) != 32 {
		return s.FinishWebhookDelivery(ctx, job, webhook.DeliveryResult{FailureReason: "signing_unavailable"})
	}
	payload, err := json.Marshal(job.Event)
	if err != nil {
		return s.FinishWebhookDelivery(ctx, job, webhook.DeliveryResult{FailureReason: "delivery_error"})
	}
	secret := webhook.DeriveSecret(master, job.SubscriptionID, job.SigningSeed)
	status, retryAfter, sendErr := sender.Send(ctx, job.EndpointURL, job.ID, secret, payload)
	result := webhook.DeliveryResult{StatusCode: status, RetryAfter: retryAfter}
	if sendErr != nil {
		var networkError net.Error
		switch {
		case errors.Is(sendErr, webhook.ErrUnsafeEndpoint):
			result.FailureReason = "unsafe_endpoint"
		case errors.As(sendErr, &networkError) && networkError.Timeout():
			result.FailureReason = "timeout"
		default:
			result.FailureReason = "network_error"
		}
	}
	return s.FinishWebhookDelivery(ctx, job, result)
}
