package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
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

type WebhookDeliveryResult struct {
	StatusCode    int
	FailureReason string
	RetryAfter    time.Duration
}

// The transport must complete its request within this lease. Stale completions cannot modify a re-leased delivery.
const WebhookLeaseDuration = 60 * time.Second

const webhookDue = `d.status IN ('pending', 'retrying', 'leased')
	AND COALESCE(d.next_attempt_at, d.lease_expires_at) <= statement_timestamp()`

const webhookDeliveryAuthorized = webhookSubscriptionAuthorized + ` AND (` + webhookDeliveryCustomerPayloadSQL + `) IS NOT NULL`

// Keep due rows and existing leases recoverable while either endpoint is in the project recycle bin.
const webhookDeliveryProjectScopesActive = `customer_event_project_scopes_active(d.tenant_id, s.project_id, d.event_type, d.payload)`

func (s *Store) LeaseWebhookDelivery(ctx context.Context) (*WebhookJob, error) {
	enqueueErr := s.enqueueWebhookDeliveries(ctx)
	if err := s.finishOverdueWebhookDeliveries(ctx); err != nil {
		return nil, errors.Join(enqueueErr, err)
	}
	job := WebhookJob{LeaseToken: uuid.NewString()}
	var payload []byte
	var projectID, eventID, eventType string
	err := s.db.QueryRowContext(ctx, `WITH due AS MATERIALIZED (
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
		job.LeaseToken, int(WebhookLeaseDuration/time.Second)).Scan(&job.ID, &job.TenantID, &job.SubscriptionID, &job.EndpointURL,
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

func (s *Store) finishOverdueWebhookDeliveries(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `WITH stale AS MATERIALIZED (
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

func (s *Store) CheckWebhookDelivery(ctx context.Context, job WebhookJob) (bool, error) {
	payload, err := json.Marshal(job.Event)
	if err != nil {
		return false, err
	}
	var currentPayload []byte
	var projectID, eventID, eventType string
	// A still-visible event may have lost fields since it was leased. Compare the exact
	// public projection that the transport signs. Re-leasing builds a fresh body.
	err = s.db.QueryRowContext(ctx, `SELECT s.project_id, d.event_id, d.event_type, (`+webhookDeliveryCustomerPayloadSQL+`)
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

func (s *Store) FinishWebhookDelivery(ctx context.Context, job WebhookJob, result WebhookDeliveryResult) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var authorized bool
	var now, deadline time.Time
	var attempts int
	err = tx.QueryRowContext(ctx, `SELECT `+webhookDeliveryAuthorized+`, statement_timestamp(), d.deadline_at, d.cycle_attempts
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
	status, reason, next := webhookOutcome(result, authorized, now, deadline, attempts)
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
	return tx.Commit()
}

func webhookOutcome(result WebhookDeliveryResult, authorized bool, now, deadline time.Time, attempts int) (status, reason string, next *time.Time) {
	if !authorized {
		return "canceled", "authorization_revoked", nil
	}
	if result.StatusCode >= 200 && result.StatusCode < 300 {
		return "delivered", "", nil
	}
	reason, retry := webhookFailure(result)
	if !retry {
		return "failed", reason, nil
	}
	const maxDelay = time.Hour
	base := min(50*time.Minute, (30*time.Second)<<min(max(0, attempts-1), 7))
	delay := max(base, min(result.RetryAfter, maxDelay))
	remaining := deadline.Sub(now)
	if delay >= remaining {
		return "failed", "retry_window_exhausted", nil
	}
	// Spread retries that share a backoff or Retry-After. Leave room for the
	// database's microsecond timestamp precision at the end of the retry window.
	spread := max(0, min(delay/5, maxDelay-delay, remaining-delay-time.Microsecond))
	retryAt := now.Add(delay + time.Duration(rand.Int64N(int64(spread)+1)))
	return "retrying", reason, &retryAt
}

func webhookFailure(result WebhookDeliveryResult) (reason string, retry bool) {
	if result.StatusCode >= 100 && result.StatusCode <= 599 {
		return "http_status", result.StatusCode == 429 || result.StatusCode >= 500
	}
	switch result.FailureReason {
	case "", "network_error":
		return "network_error", true
	case "timeout":
		return "timeout", true
	case "unsafe_endpoint", "signing_unavailable", "delivery_error":
		return result.FailureReason, false
	default:
		return "delivery_error", false
	}
}
