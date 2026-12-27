package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

const maxNotificationChannelAttempts = 10

type NotificationChannelSender interface {
	SendNotificationChannel(ctx context.Context, kind, endpoint string, secret []byte, deliveryID string,
		content notificationbiz.NotificationContent) webhookbiz.DeliveryResult
}

// EnqueueChannelDeliveryTx writes against the channel reference locked by the caller.
func EnqueueChannelDeliveryTx(ctx context.Context, tx *sql.Tx, delivery ChannelDelivery) error {
	id, err := platformid.NewString()
	if err != nil {
		return err
	}
	if delivery.RecordID == "" {
		_, err := tx.ExecContext(ctx, `INSERT INTO notification_channel_deliveries
			(tenant_id,project_id,run_id,space_id,channel_id,channel_kind,channel_generation,id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (tenant_id,project_id,run_id) DO NOTHING`,
			delivery.TenantID, delivery.ProjectID, delivery.RunID, delivery.SpaceID, delivery.ChannelID,
			delivery.ChannelKind, delivery.Generation, id)
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO notification_channel_deliveries
		(tenant_id,project_id,run_id,record_id,space_id,channel_id,channel_kind,channel_generation,id,notification_template)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb) ON CONFLICT (tenant_id,project_id,run_id) DO NOTHING`,
		delivery.TenantID, delivery.ProjectID, delivery.RunID, delivery.RecordID, delivery.SpaceID, delivery.ChannelID,
		delivery.ChannelKind, delivery.Generation, id, string(delivery.Template))
	return err
}

// CancelRuleChannelDeliveriesTx clears pending leases in the rule-deletion transaction.
func CancelRuleChannelDeliveriesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, ruleID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE notification_channel_deliveries d
		SET status='canceled',failure_reason='rule_deleted',finished_at=statement_timestamp(),
			next_attempt_at=NULL,lease_token=NULL,lease_expires_at=NULL
		FROM automation_runs run
		WHERE (run.tenant_id,run.project_id,run.rule_id)=($1,$2,$3)
			AND (d.tenant_id,d.project_id,d.run_id)=(run.tenant_id,run.project_id,run.id)
			AND d.status IN ('pending','retrying','leased')`, tenantID, projectID, ruleID)
	return err
}

type notificationChannelDeliveryLease struct {
	notificationChannelScope
	id, projectID, recordID, runID  string
	token, kind, status, originKind string
	generation                      int64
	attemptCount                    int
	deadline, expiresAt             time.Time
}

const notificationChannelCandidatesPerPoll = 16

const notificationChannelInflightSQL = `WITH inflight AS MATERIALIZED (
	SELECT tenant_id, space_id, channel_id, count(*) OVER (PARTITION BY tenant_id) AS tenant_count
	FROM notification_channel_deliveries
	WHERE ($1::text = '' OR tenant_id = $1) AND status='leased' AND lease_expires_at > statement_timestamp()
)`

const notificationChannelRouteJoinSQL = ` LEFT JOIN job_delivery_scopes route
	ON (route.queue_kind,route.tenant_id,route.route_key) = ($2,d.tenant_id,d.space_id || '/' || d.channel_id)`

const notificationChannelLeaseEligibleSQL = `d.status IN ('pending','retrying','leased')
	AND COALESCE(d.next_attempt_at,d.lease_expires_at)<=statement_timestamp()
	AND (route.blocked_until IS NULL OR route.blocked_until<=statement_timestamp())
	AND NOT EXISTS (SELECT 1 FROM inflight active WHERE active.tenant_id=d.tenant_id
		AND ((active.space_id,active.channel_id)=(d.space_id,d.channel_id) OR active.tenant_count>=$3))`

func (s *Service) leaseNotificationChannelDelivery(ctx context.Context) (notificationChannelDeliveryLease, error) {
	ctx, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	skipped := make([]string, 0)
	for range notificationChannelCandidatesPerPoll {
		var tenantID string
		var job notificationChannelDeliveryLease
		err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			err := tx.QueryRowContext(ctx, notificationChannelInflightSQL+`
				SELECT tenant_id FROM (
					SELECT DISTINCT d.tenant_id, COALESCE(tenant_lane.last_claimed_at,'-infinity'::timestamptz) AS last_claimed_at
					FROM notification_channel_deliveries d
					LEFT JOIN job_delivery_scopes tenant_lane
						ON (tenant_lane.queue_kind,tenant_lane.tenant_id,tenant_lane.route_key) = ($2,d.tenant_id,'')
					`+notificationChannelRouteJoinSQL+`
					WHERE `+notificationChannelLeaseEligibleSQL+` AND NOT (d.tenant_id = ANY($4::text[]))
				) ready ORDER BY last_claimed_at,tenant_id LIMIT 1`,
				"", jobs.NotificationChannelDeliveryQueue, jobs.DeliveryTenantLimit, skipped).Scan(&tenantID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			locked, err := jobs.TryLockDeliveryTenantTx(ctx, tx, jobs.NotificationChannelDeliveryQueue, tenantID)
			if err != nil || !locked {
				return err
			}
			job, err = claimNotificationChannelDeliveryTx(ctx, tx, tenantID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		})
		if err != nil || job.id != "" {
			return job, err
		}
		if tenantID == "" {
			break
		}
		skipped = append(skipped, tenantID)
	}
	return notificationChannelDeliveryLease{}, sql.ErrNoRows
}

func notificationChannelRouteKey(spaceID, channelID string) string {
	return spaceID + "/" + channelID
}

func claimNotificationChannelDeliveryTx(ctx context.Context, tx *sql.Tx, tenantID string) (notificationChannelDeliveryLease, error) {
	var job notificationChannelDeliveryLease
	token, err := platformid.NewString()
	if err != nil {
		return job, err
	}
	job.token = token
	err = tx.QueryRowContext(ctx, notificationChannelInflightSQL+`, due AS MATERIALIZED (
		SELECT d.tenant_id,d.id,CASE
			WHEN d.attempt_count>=$6 THEN 'retry_limit_reached'
			WHEN d.deadline_at<=statement_timestamp() THEN 'retry_window_exhausted' END AS terminal_reason
		FROM notification_channel_deliveries d `+notificationChannelRouteJoinSQL+`
		WHERE d.tenant_id=$1 AND `+notificationChannelLeaseEligibleSQL+`
		ORDER BY COALESCE(route.last_claimed_at,'-infinity'::timestamptz),COALESCE(d.next_attempt_at,d.lease_expires_at),d.id
		LIMIT 1 FOR UPDATE OF d SKIP LOCKED
	)
	UPDATE notification_channel_deliveries d SET
		status=CASE WHEN due.terminal_reason IS NULL THEN 'leased' ELSE 'failed' END,
		attempt_count=attempt_count+(due.terminal_reason IS NULL)::integer,
		last_attempt_at=CASE WHEN due.terminal_reason IS NULL THEN statement_timestamp() ELSE last_attempt_at END,
		last_due_at=CASE WHEN due.terminal_reason IS NULL THEN COALESCE(d.next_attempt_at,d.last_due_at) ELSE d.last_due_at END,
		deadline_at=COALESCE(deadline_at,statement_timestamp()+interval '24 hours'),
		lease_token=CASE WHEN due.terminal_reason IS NULL THEN $4::uuid END,
		lease_expires_at=CASE WHEN due.terminal_reason IS NULL THEN statement_timestamp()+$5::integer*interval '1 second' END,
		next_attempt_at=NULL,
		failure_reason=due.terminal_reason,
		finished_at=CASE WHEN due.terminal_reason IS NOT NULL THEN statement_timestamp() END
	FROM due WHERE (d.tenant_id,d.id)=(due.tenant_id,due.id)
	RETURNING d.tenant_id,d.space_id,d.channel_id,d.channel_kind,d.channel_generation,d.id,d.project_id,COALESCE(d.record_id::text,''),d.run_id,
		d.origin_kind,d.status,d.attempt_count,d.deadline_at,COALESCE(d.lease_expires_at,statement_timestamp())`,
		tenantID, jobs.NotificationChannelDeliveryQueue, jobs.DeliveryTenantLimit, token,
		int(webhook.DeliveryLeaseDuration/time.Second), maxNotificationChannelAttempts).
		Scan(&job.tenantID, &job.spaceID, &job.channelID, &job.kind, &job.generation, &job.id, &job.projectID, &job.recordID,
			&job.runID, &job.originKind, &job.status, &job.attemptCount, &job.deadline, &job.expiresAt)
	if err != nil {
		return notificationChannelDeliveryLease{}, err
	}
	return job, jobs.TouchDeliveryScopeTx(ctx, tx, jobs.NotificationChannelDeliveryQueue, tenantID,
		notificationChannelRouteKey(job.spaceID, job.channelID))
}

// RunNextNotificationChannelDelivery advances one due delivery. Acquiring a
// lease consumes an attempt, including processes that fail before sending.
// A request authorized by preflight may be in flight when a rule or channel is
// canceled. Cancellation clears the lease and takes precedence in the receipt.
func (s *Service) RunNextNotificationChannelDelivery(ctx context.Context, sender NotificationChannelSender) (bool, error) {
	if sender == nil {
		return false, errors.New("notification channel sender is required")
	}
	job, err := s.leaseNotificationChannelDelivery(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if job.status == "failed" {
		return true, nil
	}
	return true, s.deliverNotificationChannel(ctx, job, sender)
}

type notificationChannelCredentials struct {
	enabled        bool
	kind           string
	generation     int64
	endpointCipher []byte
	webhookSeed    []byte
	feishuCipher   []byte
}

func lockNotificationDeliveryChannel(ctx context.Context, tx *sql.Tx, job notificationChannelDeliveryLease) (notificationChannelCredentials, error) {
	var credentials notificationChannelCredentials
	err := tx.QueryRowContext(ctx, `SELECT enabled AND deleted_at IS NULL,kind,generation,
		endpoint_ciphertext,webhook_signing_seed,feishu_secret_ciphertext
		FROM notification_channels WHERE (tenant_id,space_id,id)=($1,$2,$3) FOR SHARE`,
		job.tenantID, job.spaceID, job.channelID).Scan(&credentials.enabled, &credentials.kind, &credentials.generation,
		&credentials.endpointCipher, &credentials.webhookSeed, &credentials.feishuCipher)
	return credentials, err
}

func (s *Service) deliverNotificationChannel(ctx context.Context, job notificationChannelDeliveryLease, sender NotificationChannelSender) error {
	dispatch, err := s.prepareNotificationChannelDelivery(ctx, job)
	if err != nil {
		return errors.Join(err, s.settleNotificationChannelDelivery(ctx, job, webhookbiz.DeliveryResult{FailureReason: "network_error"}, false))
	}
	if dispatch == nil {
		return nil
	}
	send, cancel := context.WithTimeout(ctx, min(20*time.Second, time.Until(dispatch.deadline)))
	defer cancel()
	if err := send.Err(); err != nil {
		return errors.Join(err, s.settleNotificationChannelDelivery(ctx, job, webhookbiz.DeliveryResult{FailureReason: "network_error"}, false))
	}
	result := sender.SendNotificationChannel(send, job.kind, dispatch.endpoint, dispatch.secret, job.id, dispatch.content)
	return s.settleNotificationChannelDelivery(ctx, job, result, true)
}

func (s *Service) settleNotificationChannelDelivery(attemptCtx context.Context, job notificationChannelDeliveryLease,
	result webhookbiz.DeliveryResult, transportAttempted bool) error {
	ctx, cancel := jobrunner.SettlementContext(attemptCtx)
	defer cancel()
	tx, err := s.tx.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	status, reason, next := notificationChannelOutcome(result, job, now)
	settled, err := updateNotificationChannelDelivery(ctx, tx, job, status, reason, result.StatusCode, next)
	if err != nil {
		return err
	}
	if settled && transportAttempted {
		if err := jobs.RecordDeliveryOutcomeTx(ctx, tx, jobs.NotificationChannelDeliveryQueue, job.tenantID,
			notificationChannelRouteKey(job.spaceID, job.channelID), result.FailureReason == "timeout"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type notificationChannelDispatch struct {
	endpoint string
	secret   []byte
	content  notificationbiz.NotificationContent
	deadline time.Time
}

func (s *Service) prepareNotificationChannelDelivery(ctx context.Context, job notificationChannelDeliveryLease) (*notificationChannelDispatch, error) {
	// All rendered fields and charts share one authorization and data snapshot. Retry
	// serialization conflicts under the same lease, before contacting the sender.
	options := &sql.TxOptions{Isolation: sql.LevelRepeatableRead}
	for attempts := 1; ; attempts++ {
		dispatch, err := s.prepareNotificationChannelDeliveryOnce(ctx, job, options)
		var postgresErr interface{ SQLState() string }
		if attempts == 3 || !errors.As(err, &postgresErr) || postgresErr.SQLState() != "40001" {
			return dispatch, err
		}
	}
}

func (s *Service) prepareNotificationChannelDeliveryOnce(ctx context.Context, job notificationChannelDeliveryLease,
	options *sql.TxOptions,
) (*notificationChannelDispatch, error) {
	tx, err := s.tx.DB().BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Read authorization and render against the same project and channel state.
	// Release these locks before invoking the sender.
	var spaceID string
	err = tx.QueryRowContext(ctx, `SELECT space_id FROM projects
		WHERE (tenant_id,id)=($1,$2) AND project_scope_is_active(tenant_id,id) FOR SHARE`,
		job.tenantID, job.projectID).Scan(&spaceID)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && spaceID != job.spaceID:
		return nil, finishNotificationChannelDelivery(ctx, tx, job, "canceled", "authorization_revoked", 0, nil)
	case err != nil:
		return nil, err
	}
	credentials, err := lockNotificationDeliveryChannel(ctx, tx, job)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, finishNotificationChannelDelivery(ctx, tx, job, "canceled", "channel_changed", 0, nil)
	case err != nil:
		return nil, err
	case !credentials.enabled || credentials.generation != job.generation || credentials.kind != job.kind:
		return nil, finishNotificationChannelDelivery(ctx, tx, job, "canceled", "channel_changed", 0, nil)
	}
	delivery, authorized, err := s.loadNotificationDeliveryAuthority(ctx, tx, job)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !authorized {
		return nil, finishNotificationChannelDelivery(ctx, tx, job, "canceled", "authorization_revoked", 0, nil)
	}
	endpoint, secret, failure := s.notificationDeliveryEndpoint(job, credentials)
	if failure != "" {
		return nil, finishNotificationChannelDelivery(ctx, tx, job, "failed", failure, 0, nil)
	}
	content, err := s.renderNotificationChannelDelivery(ctx, tx, job, delivery)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, finishNotificationChannelDelivery(ctx, tx, job, "canceled", "authorization_revoked", 0, nil)
	}
	if err != nil {
		return nil, err
	}
	checkedAt := time.Now()
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, err
	}
	if !job.expiresAt.After(now) {
		return nil, nil
	}
	if job.attemptCount > 1 && !job.deadline.After(now) {
		return nil, finishNotificationChannelDelivery(ctx, tx, job, "failed", "retry_window_exhausted", 0, nil)
	}
	dispatchUntil := job.expiresAt
	if job.attemptCount > 1 && job.deadline.Before(dispatchUntil) {
		dispatchUntil = job.deadline
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &notificationChannelDispatch{
		endpoint: string(endpoint), secret: secret, content: content, deadline: checkedAt.Add(dispatchUntil.Sub(now)),
	}, nil
}

type notificationChannelDeliveryData struct {
	raw          []byte
	title        string
	scheduledFor sql.NullTime
	renderDigest func(string) (notificationbiz.NotificationContent, error)
}

func (s *Service) loadNotificationDeliveryAuthority(ctx context.Context, tx *sql.Tx, job notificationChannelDeliveryLease) (notificationChannelDeliveryData, bool, error) {
	var data notificationChannelDeliveryData
	var installationID, publisherID string
	var authorizationID int64
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN run.origin_kind = 'metric_digest' THEN rule.actions->0 ELSE d.notification_template END,rule.name,run.scheduled_for,
		rule.installation_id,rule.authorization_id,rule.created_by_member_id
		FROM notification_channel_deliveries d
		JOIN automation_runs run ON (run.tenant_id,run.project_id,run.id)=(d.tenant_id,d.project_id,d.run_id)
		JOIN automation_rule_revisions rule ON (rule.tenant_id,rule.project_id,rule.rule_id,rule.revision)=
			(run.tenant_id,run.project_id,run.rule_id,run.rule_revision)
		WHERE (d.tenant_id,d.id,d.lease_token)=($1,$2,$3) AND d.status='leased'
			AND d.lease_expires_at>clock_timestamp() AND run.status='succeeded' FOR UPDATE OF d`,
		job.tenantID, job.id, job.token).Scan(&data.raw, &data.title, &data.scheduledFor, &installationID, &authorizationID, &publisherID)
	if err != nil {
		return data, false, err
	}
	if job.originKind == "metric_digest" {
		data.renderDigest, err = s.collaborators.LoadMetricDigest(ctx, tx, MetricDigestRequest{
			TenantID: job.tenantID, ProjectID: job.projectID, SpaceID: job.spaceID, InstallationID: installationID,
			PublisherID: publisherID, AuthorizationID: authorizationID, Action: data.raw, Title: data.title, ScheduledFor: data.scheduledFor,
		})
	} else {
		err = s.collaborators.CheckAutomationGrant(ctx, tx, job.tenantID, job.projectID, installationID, authorizationID)
	}
	if errs.HasCode(err, "automation_authority_unavailable") {
		return data, false, nil
	}
	return data, err == nil, err
}

func (s *Service) renderNotificationChannelDelivery(ctx context.Context, tx *sql.Tx, job notificationChannelDeliveryLease,
	data notificationChannelDeliveryData,
) (notificationbiz.NotificationContent, error) {
	workItemTemplate, err := s.channels.workItemTemplate(ctx, tx, job.tenantID)
	if err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	if data.renderDigest != nil {
		return data.renderDigest(notificationmodel.MetricDigestBaseURL(workItemTemplate))
	}
	var template notificationmodel.NotificationTemplate
	if err := json.Unmarshal(data.raw, &template); err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	link := notificationmodel.WorkItemURL(workItemTemplate, job.projectID, job.recordID)
	audience, err := authz.NewProjectPublicAudience(job.tenantID, []string{job.projectID})
	if err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	return s.renderChannelNotification(ctx, tx, job.tenantID, job.projectID, job.recordID, job.runID, audience, template, link)
}

func (s *Service) notificationDeliveryEndpoint(job notificationChannelDeliveryLease,
	credentials notificationChannelCredentials,
) ([]byte, []byte, string) {
	endpoint, err := s.channels.open(job.notificationChannelScope, "endpoint", credentials.endpointCipher)
	if err != nil {
		return nil, nil, "signing_unavailable"
	}
	if job.kind == notificationChannelWebhook {
		return endpoint, s.channels.deriveWebhookSecret(job.notificationChannelScope, credentials.webhookSeed), ""
	}
	if s.channels.workItemURL == "" {
		return nil, nil, "link_unavailable"
	}
	if len(credentials.feishuCipher) == 0 {
		return endpoint, nil, ""
	}
	secret, err := s.channels.open(job.notificationChannelScope, "feishu-signing", credentials.feishuCipher)
	if err != nil {
		return nil, nil, "signing_unavailable"
	}
	return endpoint, secret, ""
}

func notificationChannelOutcome(result webhookbiz.DeliveryResult, job notificationChannelDeliveryLease, now time.Time) (string, string, *time.Time) {
	if result.FailureReason == "provider_rejected" {
		return "failed", result.FailureReason, nil
	}
	rateLimited := result.FailureReason == "provider_rate_limited"
	if rateLimited {
		result.StatusCode = 429
	} else if result.FailureReason != "" && result.StatusCode >= 200 && result.StatusCode < 300 {
		result.StatusCode = 0
	}
	status, reason, next := webhookbiz.DeliveryOutcome(result, true, now, job.deadline, job.attemptCount)
	if status == "retrying" && job.attemptCount >= maxNotificationChannelAttempts {
		return "failed", "retry_limit_reached", nil
	}
	if status == "retrying" && rateLimited {
		reason = "provider_rate_limited"
	}
	return status, reason, next
}

func finishNotificationChannelDelivery(ctx context.Context, tx *sql.Tx, job notificationChannelDeliveryLease,
	status, reason string, statusCode int, next *time.Time,
) error {
	if _, err := updateNotificationChannelDelivery(ctx, tx, job, status, reason, statusCode, next); err != nil {
		return err
	}
	return tx.Commit()
}

func updateNotificationChannelDelivery(ctx context.Context, tx *sql.Tx, job notificationChannelDeliveryLease,
	status, reason string, statusCode int, next *time.Time,
) (bool, error) {
	var code any
	if statusCode >= 100 && statusCode <= 599 {
		code = statusCode
	}
	result, err := tx.ExecContext(ctx, `UPDATE notification_channel_deliveries
		SET status=$4,failure_reason=NULLIF($5,''),last_status_code=COALESCE($6,last_status_code),
			next_attempt_at=$7,lease_token=NULL,lease_expires_at=NULL,
			finished_at=CASE WHEN $7::timestamptz IS NULL THEN statement_timestamp() END
		WHERE (tenant_id,id,lease_token)=($1,$2,$3) AND status='leased' AND lease_expires_at>clock_timestamp()`,
		job.tenantID, job.id, job.token,
		status, reason, code, next)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}
