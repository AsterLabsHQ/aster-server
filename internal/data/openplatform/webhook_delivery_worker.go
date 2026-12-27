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

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

type WebhookJob struct {
	ID             string
	TenantID       string
	SubscriptionID string
	EndpointURL    string `json:"-"`
	LeaseToken     string `json:"-"`
	SigningSeed    []byte `json:"-"`
	Attempt        int
	Event          openplatformbiz.SubscriptionEvent
}

const webhookDue = `d.status IN ('pending', 'retrying', 'leased')
	AND COALESCE(d.next_attempt_at, d.lease_expires_at) <= statement_timestamp()`

const webhookDeliveryAuthorized = webhookSubscriptionAuthorized + ` AND (` + webhookDeliveryCustomerPayloadSQL + `) IS NOT NULL`

// Keep due rows and existing leases recoverable while either endpoint is in the project recycle bin.
const webhookDeliveryProjectScopesActive = `project_scope_is_active(d.tenant_id,s.project_id)
    AND (d.event_type NOT IN ` + crossSpaceLinkEventTypesSQL + ` OR (
        project_scope_is_active(d.tenant_id,d.payload #>> '{data,sourceProjectId}')
        AND project_scope_is_active(d.tenant_id,d.payload #>> '{data,targetProjectId}')))`

const webhookDeliveryCandidatesPerPoll = 16

const webhookInflightSQL = `WITH inflight AS MATERIALIZED (
	SELECT tenant_id, subscription_id, count(*) OVER (PARTITION BY tenant_id) AS tenant_count
	FROM event_webhook_deliveries
	WHERE ($1::text = '' OR tenant_id = $1) AND status = 'leased' AND lease_expires_at > statement_timestamp()
)`

const webhookRouteJoinSQL = ` LEFT JOIN job_delivery_scopes route
	ON (route.queue_kind, route.tenant_id, route.route_key) = ($2, d.tenant_id, d.subscription_id)`

const webhookRouteAvailableSQL = `(route.blocked_until IS NULL OR route.blocked_until <= statement_timestamp())
	AND NOT EXISTS (SELECT 1 FROM inflight active WHERE active.tenant_id = d.tenant_id
		AND (active.subscription_id = d.subscription_id OR active.tenant_count >= $3))`

func (s *Service) LeaseWebhookDelivery(ctx context.Context) (*WebhookJob, error) {
	job, _, err := s.leaseNextWebhookDelivery(ctx)
	return job, err
}

func (s *Service) leaseNextWebhookDelivery(ctx context.Context) (*WebhookJob, bool, error) {
	ctx, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	enqueueErr := s.EnqueueWebhookDeliveries(ctx)
	var progressed bool
	for range webhookDeliveryCandidatesPerPoll {
		job, found, err := s.claimWebhookDelivery(ctx)
		if err != nil {
			return nil, progressed, errors.Join(enqueueErr, err)
		}
		if !found {
			return nil, progressed, enqueueErr
		}
		progressed = true
		if job != nil {
			return job, progressed, nil
		}
	}
	return nil, progressed, enqueueErr
}

// claimWebhookDelivery locks one due row before evaluating the customer
// projection. A terminal candidate is finalized in the same statement.
func (s *Service) claimWebhookDelivery(ctx context.Context) (*WebhookJob, bool, error) {
	skipped := make([]string, 0)
	for range webhookDeliveryCandidatesPerPoll {
		var tenantID string
		var candidate *webhookLeaseCandidate
		err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			err := tx.QueryRowContext(ctx, webhookInflightSQL+`
				SELECT tenant_id FROM (
					SELECT DISTINCT d.tenant_id, COALESCE(tenant_lane.last_claimed_at, '-infinity'::timestamptz) AS last_claimed_at
					FROM event_webhook_deliveries d
					JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
					LEFT JOIN job_delivery_scopes tenant_lane
						ON (tenant_lane.queue_kind, tenant_lane.tenant_id, tenant_lane.route_key) = ($2, d.tenant_id, '')
					`+webhookRouteJoinSQL+`
					WHERE `+webhookDue+` AND `+webhookDeliveryProjectScopesActive+` AND `+webhookRouteAvailableSQL+`
					AND NOT (d.tenant_id = ANY($4::text[]))
				) ready ORDER BY last_claimed_at, tenant_id LIMIT 1`,
				"", jobs.WebhookDeliveryQueue, jobs.DeliveryTenantLimit, skipped).Scan(&tenantID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			locked, err := jobs.TryLockDeliveryTenantTx(ctx, tx, jobs.WebhookDeliveryQueue, tenantID)
			if err != nil || !locked {
				return err
			}
			candidate, err = claimWebhookDeliveryTx(ctx, tx, tenantID)
			return err
		})
		if err != nil {
			return nil, false, err
		}
		if candidate != nil {
			if !candidate.leased {
				return nil, true, nil
			}
			item, err := eventmodel.ReadDelivery(candidate.payload, tenantID, candidate.projectID, candidate.eventID, candidate.eventType)
			if err != nil {
				return nil, true, err
			}
			candidate.job.Event = item
			return &candidate.job, true, nil
		}
		if tenantID == "" {
			return nil, false, nil
		}
		skipped = append(skipped, tenantID)
	}
	return nil, false, nil
}

type webhookLeaseCandidate struct {
	job                           WebhookJob
	payload                       []byte
	projectID, eventID, eventType string
	leased                        bool
}

func claimWebhookDeliveryTx(ctx context.Context, tx *sql.Tx, tenantID string) (*webhookLeaseCandidate, error) {
	var candidate webhookLeaseCandidate
	job := &candidate.job
	job.LeaseToken = uuid.NewString()
	err := tx.QueryRowContext(ctx, webhookInflightSQL+`, due AS MATERIALIZED (
		SELECT d.tenant_id, d.subscription_id, d.id, d.event_id, d.event_type, d.outbox_position, d.payload, d.deadline_at
		FROM event_webhook_deliveries d JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
		`+webhookRouteJoinSQL+`
		WHERE d.tenant_id = $1 AND `+webhookDue+` AND `+webhookDeliveryProjectScopesActive+` AND `+webhookRouteAvailableSQL+`
		ORDER BY COALESCE(route.last_claimed_at, '-infinity'::timestamptz), d.outbox_position, d.id
		LIMIT 1 FOR UPDATE OF d SKIP LOCKED
	), projected AS MATERIALIZED (
		SELECT d.tenant_id, d.subscription_id, d.id, s.endpoint_url, s.signing_seed, s.project_id, d.deadline_at,
			CASE WHEN `+webhookSubscriptionAuthorized+` THEN (`+webhookDeliveryCustomerPayloadSQL+`) END AS customer_payload
		FROM due d JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
	), decision AS (
		SELECT *, CASE WHEN customer_payload IS NULL THEN 'canceled'
			WHEN deadline_at <= statement_timestamp() THEN 'failed' ELSE 'leased' END AS next_status
		FROM projected
	)
	UPDATE event_webhook_deliveries d SET status = decision.next_status,
		attempt_count = d.attempt_count + (decision.next_status = 'leased')::integer,
		cycle_attempts = d.cycle_attempts + (decision.next_status = 'leased')::integer,
		last_attempt_at = CASE WHEN decision.next_status = 'leased' THEN statement_timestamp() ELSE d.last_attempt_at END,
		last_due_at = CASE WHEN decision.next_status = 'leased' THEN COALESCE(d.next_attempt_at, d.last_due_at) ELSE d.last_due_at END,
		next_attempt_at = NULL,
		lease_expires_at = CASE WHEN decision.next_status = 'leased' THEN statement_timestamp() + ($5::integer * interval '1 second') END,
		lease_token = CASE WHEN decision.next_status = 'leased' THEN $4 END,
		deadline_at = CASE WHEN decision.next_status = 'leased' THEN COALESCE(d.deadline_at, statement_timestamp() + interval '24 hours') ELSE d.deadline_at END,
		finished_at = CASE WHEN decision.next_status <> 'leased' THEN statement_timestamp() END,
		failure_reason = CASE decision.next_status WHEN 'canceled' THEN 'authorization_revoked'
			WHEN 'failed' THEN 'retry_window_exhausted' ELSE d.failure_reason END
	FROM decision WHERE (decision.tenant_id, decision.subscription_id, decision.id) = (d.tenant_id, d.subscription_id, d.id)
	RETURNING d.id, d.tenant_id, d.subscription_id, COALESCE(decision.endpoint_url, ''), decision.signing_seed, d.attempt_count,
		decision.project_id, d.event_id, d.event_type, decision.customer_payload, d.status = 'leased'`,
		tenantID, jobs.WebhookDeliveryQueue, jobs.DeliveryTenantLimit, job.LeaseToken,
		int(webhook.DeliveryLeaseDuration/time.Second)).Scan(&job.ID, &job.TenantID, &job.SubscriptionID, &job.EndpointURL,
		&job.SigningSeed, &job.Attempt, &candidate.projectID, &candidate.eventID, &candidate.eventType, &candidate.payload, &candidate.leased)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := jobs.TouchDeliveryScopeTx(ctx, tx, jobs.WebhookDeliveryQueue, job.TenantID, job.SubscriptionID); err != nil {
		return nil, err
	}
	return &candidate, nil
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
	deadline, err := s.webhookDispatchDeadline(ctx, job)
	return !deadline.IsZero(), err
}

func (s *Service) webhookDispatchDeadline(ctx context.Context, job WebhookJob) (time.Time, error) {
	payload, err := json.Marshal(job.Event)
	if err != nil {
		return time.Time{}, err
	}
	var currentPayload []byte
	var projectID, eventID, eventType string
	var remainingMicros int64
	// A still-visible event may have lost fields since it was leased. Compare the exact
	// public projection that the transport signs. Re-leasing builds a fresh body.
	// Pair the server's statement-relative lease budget with an earlier monotonic
	// local timestamp so pool waits, query execution and projection consume it.
	started := time.Now()
	err = s.tx.DB().QueryRowContext(ctx, `SELECT s.project_id, d.event_id, d.event_type, (`+webhookDeliveryCustomerPayloadSQL+`),
		(extract(epoch FROM d.lease_expires_at - statement_timestamp()) * 1000000)::bigint
		FROM event_webhook_deliveries d
		JOIN event_subscriptions s ON (s.tenant_id, s.id) = (d.tenant_id, d.subscription_id)
		WHERE `+activeWebhookLease+` AND `+webhookSubscriptionAuthorized,
		job.TenantID, job.SubscriptionID, job.ID, job.LeaseToken).Scan(&projectID, &eventID, &eventType, &currentPayload, &remainingMicros)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil || currentPayload == nil {
		return time.Time{}, err
	}
	current, err := eventmodel.ReadDelivery(currentPayload, job.TenantID, projectID, eventID, eventType)
	if err != nil {
		return time.Time{}, err
	}
	currentBody, err := json.Marshal(current)
	if err != nil || !bytes.Equal(payload, currentBody) {
		return time.Time{}, err
	}
	deadline := started.Add(time.Duration(remainingMicros) * time.Microsecond)
	if !time.Now().Before(deadline) {
		return time.Time{}, nil
	}
	return deadline, nil
}

func (s *Service) FinishWebhookDelivery(ctx context.Context, job WebhookJob, result webhookbiz.DeliveryResult) error {
	return s.finishWebhookDelivery(ctx, job, result, true)
}

func (s *Service) finishWebhookDelivery(ctx context.Context, job WebhookJob, result webhookbiz.DeliveryResult, transportAttempted bool) error {
	settleCtx, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	return s.tx.ReadWrite(settleCtx, func(tx *sql.Tx) error {
		ctx := settleCtx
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
		status, reason, next := webhookbiz.DeliveryOutcome(result, authorized, now, deadline, attempts)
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
		if authorized && transportAttempted {
			return jobs.RecordDeliveryOutcomeTx(ctx, tx, jobs.WebhookDeliveryQueue, job.TenantID, job.SubscriptionID, result.FailureReason == "timeout")
		}
		return nil
	})
}

type WebhookSender interface {
	Send(ctx context.Context, endpoint, deliveryID string, secret, payload []byte) (int, time.Duration, error)
}

// DeliverNextWebhook reports queue progress and sends at most one job. The
// sender runs after the lease commit, outside a transaction.
func (s *Service) DeliverNextWebhook(ctx context.Context, sender WebhookSender, master []byte) (bool, error) {
	job, progressed, err := s.leaseNextWebhookDelivery(ctx)
	if err != nil || job == nil {
		return progressed, err
	}
	return true, s.SendWebhookDelivery(ctx, sender, master, *job)
}

// SendWebhookDelivery rechecks the persisted authorization and payload right
// before signing and sending a claimed delivery.
func (s *Service) SendWebhookDelivery(ctx context.Context, sender WebhookSender, master []byte, job WebhookJob) error {
	deadline, err := s.webhookDispatchDeadline(ctx, job)
	if err != nil {
		return errors.Join(err, s.finishWebhookDelivery(ctx, job, webhookbiz.DeliveryResult{FailureReason: "network_error"}, false))
	}
	if deadline.IsZero() {
		return nil
	}
	if len(job.SigningSeed) != 32 {
		return s.finishWebhookDelivery(ctx, job, webhookbiz.DeliveryResult{FailureReason: "signing_unavailable"}, false)
	}
	payload, err := json.Marshal(job.Event)
	if err != nil {
		return s.finishWebhookDelivery(ctx, job, webhookbiz.DeliveryResult{FailureReason: "delivery_error"}, false)
	}
	secret := webhookbiz.DeriveSecret(master, job.SubscriptionID, job.SigningSeed)
	send, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if send.Err() != nil {
		return s.finishWebhookDelivery(ctx, job, webhookbiz.DeliveryResult{FailureReason: "network_error"}, false)
	}
	status, retryAfter, sendErr := sender.Send(send, job.EndpointURL, job.ID, secret, payload)
	result := webhookbiz.DeliveryResult{StatusCode: status, RetryAfter: retryAfter}
	if sendErr != nil {
		var networkError net.Error
		switch {
		case errors.Is(sendErr, webhookbiz.ErrUnsafeEndpoint):
			result.FailureReason = "unsafe_endpoint"
		case errors.As(sendErr, &networkError) && networkError.Timeout():
			result.FailureReason = "timeout"
		default:
			result.FailureReason = "network_error"
		}
	}
	return s.FinishWebhookDelivery(ctx, job, result)
}
