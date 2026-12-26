package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
)

const (
	notificationMailQueueName         = jobs.DeliveryQueue("notification_mail")
	notificationMailRetryBase         = 5 * time.Second
	notificationMailRetryLimit        = 2 * time.Minute
	notificationMailInstantMaxAge     = 24 * time.Hour
	notificationMailMaxRenderAttempts = 5
	notificationMailDailyLimit        = 100
	notificationMailDailyDigestMax    = 50
	notificationMailMaxSubjectRunes   = 120
)

// errNotificationMailRender hides titles and payloads when rendering fails.
var errNotificationMailRender = errors.New("notification mail render failed")

// MailSender delivers plain-text personal notification e-mails.
type MailSender interface {
	SendPlainText(ctx context.Context, to, subject, body string) error
}

type notificationMailLease struct {
	daily          bool
	tenantID       string
	memberID       string
	notificationID string
	token          string
	attempts       int
	targetLatestAt time.Time
}

type notificationMailDispatch struct {
	to, subject, body, memberDay string
	latestAt                     time.Time
}

type notificationMailOutcome struct {
	kind, reason, memberDay string
	latestAt                time.Time
	advance, renderErr      bool
	giveUp                  bool
}

// Scheduling uses the supplied instant. Lease ownership follows the database clock.
const notificationMailInflightCTE = `WITH inflight_entries AS MATERIALIZED (
	SELECT tenant_id, recipient_member_id AS member_id FROM member_notification_mail_deliveries
	WHERE ($2::text = '' OR tenant_id = $2) AND status = 'leased' AND lease_expires_at > statement_timestamp()
	UNION ALL
	SELECT tenant_id, member_id FROM member_notification_preferences
	WHERE ($2::text = '' OR tenant_id = $2) AND email_daily_lease_token IS NOT NULL AND email_daily_lease_expires_at > statement_timestamp()
), inflight_tenants AS MATERIALIZED (
	SELECT tenant_id, count(*) AS cnt FROM inflight_entries GROUP BY tenant_id
)`

const notificationMailDailyReadySQL = `pref.email_mode = 'daily'
	AND pref.email_daily_next_at IS NOT NULL AND pref.email_daily_next_at <= $1::timestamptz
	AND (pref.email_daily_lease_expires_at IS NULL OR pref.email_daily_lease_expires_at <= statement_timestamp())`

const notificationMailRetryReadySQL = `((d.status = 'retrying' AND d.next_attempt_at <= $1::timestamptz)
	OR (d.status = 'leased' AND d.lease_expires_at <= statement_timestamp()))`

const notificationMailInstantReadySQL = `pref.email_mode = 'instant'
	AND n.read_at IS NULL
	AND n.latest_at > $1::timestamptz - interval '24 hours'
	AND n.latest_at <= $1::timestamptz - interval '2 minutes'
	AND (pref.email_since_at IS NULL OR n.latest_at > pref.email_since_at)
	AND NOT (n.kind = ANY(pref.muted_kinds))
	AND (cardinality(pref.email_kinds) = 0 OR n.kind = ANY(pref.email_kinds))
	AND (d.notification_id IS NULL OR (
		d.status IN ('sent', 'skipped', 'failed')
		AND n.latest_at > d.target_latest_at
		AND (d.sent_at IS NULL OR d.sent_at <= $1::timestamptz - interval '10 minutes')
	))`

const selectReadyNotificationMailTenantSQL = notificationMailInflightCTE + `,
ready_tenants AS (
	SELECT pref.tenant_id FROM member_notification_preferences pref
	WHERE ` + notificationMailDailyReadySQL + `
		AND NOT (pref.tenant_id = ANY($4::text[]))
		AND NOT EXISTS (SELECT 1 FROM inflight_entries ie WHERE (ie.tenant_id, ie.member_id) = (pref.tenant_id, pref.member_id))
		AND COALESCE((SELECT it.cnt FROM inflight_tenants it WHERE it.tenant_id = pref.tenant_id), 0) < $3
	UNION
	SELECT d.tenant_id FROM member_notification_mail_deliveries d
	WHERE ` + notificationMailRetryReadySQL + `
		AND NOT (d.tenant_id = ANY($4::text[]))
		AND NOT EXISTS (SELECT 1 FROM inflight_entries ie WHERE (ie.tenant_id, ie.member_id) = (d.tenant_id, d.recipient_member_id))
		AND COALESCE((SELECT it.cnt FROM inflight_tenants it WHERE it.tenant_id = d.tenant_id), 0) < $3
	UNION
	SELECT n.tenant_id FROM member_notification_preferences pref
	JOIN member_notifications n ON (n.tenant_id, n.recipient_member_id) = (pref.tenant_id, pref.member_id)
	LEFT JOIN member_notification_mail_deliveries d ON (d.tenant_id, d.notification_id) = (n.tenant_id, n.id)
	WHERE ` + notificationMailInstantReadySQL + `
		AND NOT (pref.tenant_id = ANY($4::text[]))
		AND NOT EXISTS (SELECT 1 FROM inflight_entries ie WHERE (ie.tenant_id, ie.member_id) = (pref.tenant_id, pref.member_id))
		AND COALESCE((SELECT it.cnt FROM inflight_tenants it WHERE it.tenant_id = pref.tenant_id), 0) < $3
)
SELECT ready.tenant_id FROM ready_tenants ready
LEFT JOIN LATERAL (
	SELECT d.last_attempt_at FROM member_notification_mail_deliveries d
	WHERE d.tenant_id = ready.tenant_id ORDER BY d.last_attempt_at DESC LIMIT 1
) recent_instant ON true
LEFT JOIN LATERAL (
	SELECT p.email_daily_last_attempt_at FROM member_notification_preferences p
	WHERE p.tenant_id = ready.tenant_id AND p.email_daily_last_attempt_at IS NOT NULL
	ORDER BY p.email_daily_last_attempt_at DESC LIMIT 1
) recent_daily ON true
ORDER BY GREATEST(
	COALESCE(recent_instant.last_attempt_at, '-infinity'::timestamptz),
	COALESCE(recent_daily.email_daily_last_attempt_at, '-infinity'::timestamptz)
), ready.tenant_id COLLATE "C" LIMIT 1`

const claimDailyNotificationMailSQL = notificationMailInflightCTE + `,
due AS MATERIALIZED (
	SELECT pref.tenant_id, pref.member_id FROM member_notification_preferences pref
	WHERE pref.tenant_id = $2 AND ` + notificationMailDailyReadySQL + `
		AND (SELECT count(*) FROM inflight_entries) < $3
		AND NOT EXISTS (SELECT 1 FROM inflight_entries ie WHERE (ie.tenant_id, ie.member_id) = (pref.tenant_id, pref.member_id))
	ORDER BY pref.email_daily_next_at, pref.member_id COLLATE "C" LIMIT 1 FOR UPDATE OF pref SKIP LOCKED
)
UPDATE member_notification_preferences pref
SET email_daily_lease_token = $4::uuid,
	email_daily_lease_expires_at = statement_timestamp() + $5::integer * interval '1 second',
	email_daily_attempts = pref.email_daily_attempts + 1,
	email_daily_last_attempt_at = $1::timestamptz
FROM due WHERE (pref.tenant_id, pref.member_id) = (due.tenant_id, due.member_id)
RETURNING pref.tenant_id, pref.member_id, pref.email_daily_attempts`

const claimRetryingInstantMailSQL = notificationMailInflightCTE + `,
due AS MATERIALIZED (
	SELECT d.tenant_id, d.notification_id FROM member_notification_mail_deliveries d
	WHERE d.tenant_id = $2 AND ` + notificationMailRetryReadySQL + `
		AND (SELECT count(*) FROM inflight_entries) < $3
		AND NOT EXISTS (SELECT 1 FROM inflight_entries ie WHERE (ie.tenant_id, ie.member_id) = (d.tenant_id, d.recipient_member_id))
	ORDER BY COALESCE(d.next_attempt_at, d.lease_expires_at), d.notification_id COLLATE "C" LIMIT 1 FOR UPDATE OF d SKIP LOCKED
)
UPDATE member_notification_mail_deliveries d
SET status = 'leased', attempts = d.attempts + 1, next_attempt_at = NULL,
	lease_token = $4::uuid, lease_expires_at = statement_timestamp() + $5::integer * interval '1 second',
	last_attempt_at = $1::timestamptz
FROM due WHERE (d.tenant_id, d.notification_id) = (due.tenant_id, due.notification_id)
RETURNING d.tenant_id, d.notification_id, d.recipient_member_id, d.target_latest_at, d.attempts`

const claimFreshInstantMailSQL = notificationMailInflightCTE + `,
candidate AS MATERIALIZED (
	SELECT n.tenant_id, n.id AS notification_id, n.recipient_member_id, n.latest_at
	FROM member_notification_preferences pref
	JOIN member_notifications n ON (n.tenant_id, n.recipient_member_id) = (pref.tenant_id, pref.member_id)
	LEFT JOIN member_notification_mail_deliveries d ON (d.tenant_id, d.notification_id) = (n.tenant_id, n.id)
	WHERE pref.tenant_id = $2 AND ` + notificationMailInstantReadySQL + `
		AND (SELECT count(*) FROM inflight_entries) < $3
		AND NOT EXISTS (SELECT 1 FROM inflight_entries ie WHERE (ie.tenant_id, ie.member_id) = (pref.tenant_id, pref.member_id))
	ORDER BY n.latest_at ASC, n.id COLLATE "C" LIMIT 1 FOR UPDATE OF n SKIP LOCKED
)
INSERT INTO member_notification_mail_deliveries (
	tenant_id, notification_id, recipient_member_id,
	status, target_latest_at, attempts, lease_token, lease_expires_at, last_attempt_at
)
SELECT c.tenant_id, c.notification_id, c.recipient_member_id,
	'leased', c.latest_at, 1, $4::uuid, statement_timestamp() + $5::integer * interval '1 second', $1::timestamptz
FROM candidate c
ON CONFLICT (tenant_id, notification_id) DO UPDATE
SET status = 'leased', target_latest_at = EXCLUDED.target_latest_at, attempts = 1, next_attempt_at = NULL,
	lease_token = EXCLUDED.lease_token, lease_expires_at = EXCLUDED.lease_expires_at,
	last_attempt_at = EXCLUDED.last_attempt_at, failure_reason = NULL
WHERE member_notification_mail_deliveries.status IN ('sent', 'skipped', 'failed')
	AND EXCLUDED.target_latest_at > member_notification_mail_deliveries.target_latest_at
	AND (member_notification_mail_deliveries.sent_at IS NULL
		OR member_notification_mail_deliveries.sent_at <= $1::timestamptz - interval '10 minutes')
RETURNING tenant_id, notification_id, recipient_member_id, target_latest_at, attempts`

const notificationMailMemberStateSQL = `SELECT t.name,
	COALESCE(m.kind = 'human' AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status = 'active', false),
	COALESCE((
		SELECT c.normalized_value FROM account_contacts c
		WHERE c.user_id = u.id AND c.kind = 'email' AND c.verified_at IS NOT NULL
		ORDER BY c.verified_at ASC, c.normalized_value COLLATE "C" ASC LIMIT 1
	), ''),
	pref.email_mode, to_jsonb(pref.email_kinds), to_jsonb(pref.muted_kinds), to_jsonb(pref.muted_project_ids),
	pref.email_time_zone, pref.email_daily_hour, pref.email_since_at,
	COALESCE(to_char(pref.email_sent_day, 'YYYY-MM-DD'), ''), pref.email_sent_count
FROM member_notification_preferences pref
JOIN tenants t ON t.id = pref.tenant_id
JOIN tenant_members m ON (m.tenant_id, m.id) = (pref.tenant_id, pref.member_id)
LEFT JOIN users u ON u.id = m.user_id
WHERE (pref.tenant_id, pref.member_id) = ($1, $2)`

const notificationMailPreferenceFilterSQL = ` AND notification.read_at IS NULL
	AND NOT (notification.kind = ANY($4::text[]))
	AND (notification_project.id IS NULL
		OR notification.kind = ANY($7::text[])
		OR NOT (notification_project.id = ANY($5::text[])))
	AND (cardinality($6::text[]) = 0 OR notification.kind = ANY($6::text[]))`

// DeliverNextNotificationMail claims and sends one due personal notification
// e-mail (instant or daily digest). Without a sender it stays idle.
func (s *Service) DeliverNextNotificationMail(ctx context.Context, sender MailSender) (bool, error) {
	return s.DeliverNextNotificationMailAt(ctx, sender, s.now())
}

// DeliverNextNotificationMailAt runs one delivery step at the supplied instant.
func (s *Service) DeliverNextNotificationMailAt(ctx context.Context, sender MailSender, now time.Time) (bool, error) {
	if sender == nil {
		return false, nil
	}
	now = now.UTC()
	started := time.Now()
	job, err := s.claimNextNotificationMail(ctx, now)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dispatch, skip, err := s.prepareNotificationMail(ctx, job, now)
	if err != nil {
		return true, errors.Join(err, s.settleNotificationMail(ctx, job, now, notificationMailOutcome{
			kind: "failed", latestAt: job.targetLatestAt, renderErr: true,
		}))
	}
	if skip != nil {
		return true, s.settleNotificationMail(ctx, job, now, *skip)
	}
	if dispatch == nil {
		return true, nil
	}
	// Charge claim and rendering time against the lease without comparing clocks.
	remaining := webhook.DeliveryLeaseDuration - time.Since(started)
	if remaining <= 0 {
		return true, nil
	}
	sendCtx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	if sendErr := sender.SendPlainText(sendCtx, dispatch.to, dispatch.subject, dispatch.body); sendErr != nil {
		safeErr := smtpmail.SanitizeError(sendCtx, sendErr)
		return true, errors.Join(safeErr, s.settleNotificationMail(ctx, job, now, notificationMailOutcome{
			kind: "failed", latestAt: dispatch.latestAt,
		}))
	}
	return true, s.settleNotificationMail(ctx, job, now, notificationMailOutcome{
		kind: "sent", latestAt: dispatch.latestAt, memberDay: dispatch.memberDay,
	})
}

func (s *Service) claimNextNotificationMail(ctx context.Context, now time.Time) (notificationMailLease, error) {
	claimCtx, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	skipped := make([]string, 0)
	for range notificationChannelCandidatesPerPoll {
		var tenantID string
		var job notificationMailLease
		err := s.tx.ReadWrite(claimCtx, func(tx *sql.Tx) error {
			err := tx.QueryRowContext(claimCtx, selectReadyNotificationMailTenantSQL,
				now, "", jobs.DeliveryTenantLimit, skipped).Scan(&tenantID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			locked, err := jobs.TryLockDeliveryTenantTx(claimCtx, tx, notificationMailQueueName, tenantID)
			if err != nil || !locked {
				return err
			}
			job, err = claimTenantNotificationMailTx(claimCtx, tx, tenantID, now)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		})
		if err != nil || job.token != "" {
			return job, err
		}
		if tenantID == "" {
			break
		}
		skipped = append(skipped, tenantID)
	}
	return notificationMailLease{}, sql.ErrNoRows
}

func claimTenantNotificationMailTx(ctx context.Context, tx *sql.Tx, tenantID string, now time.Time) (notificationMailLease, error) {
	token, err := platformid.NewString()
	if err != nil {
		return notificationMailLease{}, err
	}
	leaseSeconds := int(webhook.DeliveryLeaseDuration / time.Second)
	var job notificationMailLease
	err = tx.QueryRowContext(ctx, claimDailyNotificationMailSQL,
		now, tenantID, jobs.DeliveryTenantLimit, token, leaseSeconds).
		Scan(&job.tenantID, &job.memberID, &job.attempts)
	if err == nil {
		job.daily, job.token = true, token
		return job, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return notificationMailLease{}, err
	}
	if job, err := scanInstantMailLease(tx.QueryRowContext(ctx, claimRetryingInstantMailSQL,
		now, tenantID, jobs.DeliveryTenantLimit, token, leaseSeconds), token); err == nil || !errors.Is(err, sql.ErrNoRows) {
		return job, err
	}
	return scanInstantMailLease(tx.QueryRowContext(ctx, claimFreshInstantMailSQL,
		now, tenantID, jobs.DeliveryTenantLimit, token, leaseSeconds), token)
}

func scanInstantMailLease(row *sql.Row, token string) (notificationMailLease, error) {
	var job notificationMailLease
	if err := row.Scan(&job.tenantID, &job.notificationID, &job.memberID, &job.targetLatestAt, &job.attempts); err != nil {
		return notificationMailLease{}, err
	}
	job.token = token
	job.targetLatestAt = job.targetLatestAt.UTC()
	return job, nil
}

type notificationMailMemberState struct {
	orgName, email, mode, timeZone, sentDay string
	active                                  bool
	dailyHour, sentCount                    int
	emailKinds, mutedKinds, mutedProjectIDs []string
	sinceAt                                 *time.Time
}

func (s *Service) prepareNotificationMail(ctx context.Context, job notificationMailLease, now time.Time) (*notificationMailDispatch, *notificationMailOutcome, error) {
	var dispatch *notificationMailDispatch
	var skip *notificationMailOutcome
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		actor, err := authz.NewMemberSubject(job.tenantID, job.memberID)
		if err != nil {
			skip = &notificationMailOutcome{kind: "skipped", reason: "member_inactive"}
			return nil
		}
		var state notificationMailMemberState
		var emailKindsRaw, mutedKindsRaw, mutedProjectsRaw []byte
		var sinceAt sql.NullTime
		err = tx.QueryRowContext(ctx, notificationMailMemberStateSQL, job.tenantID, job.memberID).
			Scan(&state.orgName, &state.active, &state.email, &state.mode,
				&emailKindsRaw, &mutedKindsRaw, &mutedProjectsRaw,
				&state.timeZone, &state.dailyHour, &sinceAt, &state.sentDay, &state.sentCount)
		if errors.Is(err, sql.ErrNoRows) {
			skip = &notificationMailOutcome{kind: "skipped", reason: "member_inactive"}
			return nil
		}
		if err != nil {
			return err
		}
		if err := errors.Join(
			json.Unmarshal(emailKindsRaw, &state.emailKinds),
			json.Unmarshal(mutedKindsRaw, &state.mutedKinds),
			json.Unmarshal(mutedProjectsRaw, &state.mutedProjectIDs),
		); err != nil {
			return err
		}
		if sinceAt.Valid {
			t := sinceAt.Time.UTC()
			state.sinceAt = &t
		}
		if !validEmailTimeZone(state.timeZone) {
			state.timeZone = notificationmodel.DefaultEmailTimeZone
		}
		skipWith := func(reason string) error {
			skip = &notificationMailOutcome{kind: "skipped", reason: reason}
			return nil
		}
		if (job.daily && state.mode != notificationmodel.EmailModeDaily) ||
			(!job.daily && state.mode != notificationmodel.EmailModeInstant) {
			return skipWith("mode_changed")
		}
		if !state.active {
			return skipWith("member_inactive")
		}
		if s.collaborators.Inbox.Authorize != nil {
			if _, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationReadPermission); err != nil {
				if _, ok := errs.As(err); ok {
					return skipWith("member_inactive")
				}
				return err
			}
		}
		if state.email == "" {
			return skipWith("no_verified_email")
		}
		loc, err := time.LoadLocation(state.timeZone)
		if err != nil {
			loc = time.UTC
		}
		memberDay := now.In(loc).Format("2006-01-02")
		if state.sentDay == memberDay && state.sentCount >= notificationMailDailyLimit {
			skip = &notificationMailOutcome{kind: "skipped", reason: "daily_limit", advance: job.daily}
			return nil
		}
		workItemTemplate, baseOrigin, err := s.notificationMailLinks(ctx, tx, job.tenantID)
		if err != nil {
			return err
		}

		visibility := memberNotificationVisibilityStart +
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
			memberNotificationVisibilityDeleted +
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
		exempt := notificationmodel.ProjectMuteExemptKinds()

		if !job.daily {
			if !job.targetLatestAt.After(now.Add(-notificationMailInstantMaxAge)) {
				skip = &notificationMailOutcome{kind: "skipped", reason: "expired", giveUp: true}
				return nil
			}
			item, err := scanMemberNotification(tx.QueryRowContext(ctx,
				`SELECT `+memberNotificationColumns+memberNotificationFrom+` WHERE `+visibility+
					` AND notification.id = $3`+notificationMailPreferenceFilterSQL,
				job.tenantID, job.memberID, job.notificationID, state.mutedKinds, state.mutedProjectIDs, state.emailKinds, exempt))
			if errors.Is(err, sql.ErrNoRows) {
				return skipWith("not_eligible")
			}
			if err != nil {
				return err
			}
			if !item.LatestAt.After(now.Add(-notificationMailInstantMaxAge)) {
				skip = &notificationMailOutcome{kind: "skipped", reason: "expired", giveUp: true}
				return nil
			}
			if state.sinceAt != nil && !item.LatestAt.After(*state.sinceAt) {
				return skipWith("not_eligible")
			}
			rendered, _, err := s.renderMailNotifications(ctx, tx, actor, []notificationbiz.MemberNotification{item}, false)
			if err != nil {
				return err
			}
			subject, body := formatInstantNotificationMail(state.orgName, rendered[0], workItemTemplate, baseOrigin)
			dispatch = &notificationMailDispatch{to: state.email, subject: subject, body: body, latestAt: rendered[0].LatestAt, memberDay: memberDay}
			return nil
		}

		var totalCount int
		var maxLatestAt sql.NullTime
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*), MAX(notification.latest_at)`+memberNotificationFrom+` WHERE `+visibility+
				` AND ($3::timestamptz IS NULL OR notification.latest_at > $3::timestamptz)`+
				` AND notification.latest_at <= $8::timestamptz`+notificationMailPreferenceFilterSQL,
			job.tenantID, job.memberID, state.sinceAt, state.mutedKinds, state.mutedProjectIDs, state.emailKinds, exempt, now).
			Scan(&totalCount, &maxLatestAt); err != nil {
			return err
		}
		if totalCount == 0 || !maxLatestAt.Valid {
			return skipWith("no_notices")
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT `+memberNotificationColumns+memberNotificationFrom+` WHERE `+visibility+
				` AND ($3::timestamptz IS NULL OR notification.latest_at > $3::timestamptz)`+
				` AND notification.latest_at <= $8::timestamptz`+notificationMailPreferenceFilterSQL+
				` ORDER BY notification.latest_at DESC, notification.id DESC LIMIT $9`,
			job.tenantID, job.memberID, state.sinceAt, state.mutedKinds, state.mutedProjectIDs, state.emailKinds, exempt, now, notificationMailDailyDigestMax)
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, scanMemberNotification)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return skipWith("no_notices")
		}
		rendered, dropped, err := s.renderMailNotifications(ctx, tx, actor, items, true)
		if err != nil {
			return err
		}
		subject, body := formatDailyNotificationMail(state.orgName, rendered, max(len(rendered), totalCount-dropped), workItemTemplate, baseOrigin)
		dispatch = &notificationMailDispatch{to: state.email, subject: subject, body: body, latestAt: maxLatestAt.Time.UTC(), memberDay: memberDay}
		return nil
	})
	return dispatch, skip, err
}

// renderMailNotifications reuses inbox rendering and isolates single-item
// failures in daily digests so a poisoned notice does not block healthy ones.
func (s *Service) renderMailNotifications(ctx context.Context, tx *sql.Tx, actor authz.Subject,
	items []notificationbiz.MemberNotification, allowPartial bool,
) ([]notificationbiz.MemberNotification, int, error) {
	if !allowPartial {
		if err := s.renderMemberNotificationsWithoutActions(ctx, tx, actor, items); err != nil {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			return nil, 0, errNotificationMailRender
		}
		return items, 0, nil
	}
	orig := slices.Clone(items)
	if err := platformdb.WithSavepoint(ctx, tx, func() error {
		return s.renderMemberNotificationsWithoutActions(ctx, tx, actor, items)
	}); err == nil {
		return items, 0, nil
	} else if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	if len(orig) == 1 {
		return nil, 0, errNotificationMailRender
	}
	rendered := make([]notificationbiz.MemberNotification, 0, len(orig))
	dropped := 0
	for _, candidate := range orig {
		single := []notificationbiz.MemberNotification{candidate}
		if err := platformdb.WithSavepoint(ctx, tx, func() error {
			return s.renderMemberNotificationsWithoutActions(ctx, tx, actor, single)
		}); err != nil {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			dropped++
			continue
		}
		rendered = append(rendered, single[0])
	}
	if len(rendered) == 0 {
		return nil, dropped, errNotificationMailRender
	}
	return rendered, dropped, nil
}

func (s *Service) notificationMailLinks(ctx context.Context, tx *sql.Tx, tenantID string) (string, string, error) {
	if s.channels.workItemURL != "" {
		template, err := s.channels.workItemTemplate(ctx, tx, tenantID)
		if err != nil {
			return "", "", err
		}
		origin := notificationmodel.MetricDigestBaseURL(template)
		if origin == "" {
			if parsed, err := url.Parse(notificationmodel.WorkItemURL(template, "project", "record")); err == nil &&
				(parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" {
				origin = parsed.Scheme + "://" + parsed.Host
			}
		}
		return template, origin, nil
	}
	if s.channels.organizationOrigin != nil {
		origin, err := s.channels.organizationOrigin(ctx, tx, tenantID)
		return "", origin, err
	}
	return "", "", nil
}

func (s *Service) settleNotificationMail(attemptCtx context.Context, job notificationMailLease, now time.Time, outcome notificationMailOutcome) error {
	ctx, cancel := jobrunner.SettlementContext(attemptCtx)
	defer cancel()
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if job.daily {
			return settleDailyMailTx(ctx, tx, job, now, outcome)
		}
		return settleInstantMailTx(ctx, tx, job, now, outcome)
	})
}

func settleDailyMailTx(ctx context.Context, tx *sql.Tx, job notificationMailLease, now time.Time, outcome notificationMailOutcome) error {
	var mode, timeZone string
	var dailyHour int
	err := tx.QueryRowContext(ctx, `SELECT email_mode, email_time_zone, email_daily_hour
		FROM member_notification_preferences
		WHERE (tenant_id, member_id, email_daily_lease_token) = ($1, $2, $3::uuid)
			AND email_daily_lease_expires_at > clock_timestamp()
		FOR UPDATE`, job.tenantID, job.memberID, job.token).Scan(&mode, &timeZone, &dailyHour)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var nextAt, sinceAt *time.Time
	var sentDay *string
	resetAttempts := true
	if outcome.kind == "sent" {
		sentDay = &outcome.memberDay
	}
	// If preferences changed away from daily during SMTP, keep the new mode,
	// schedule, and cutoff intact while releasing the lease and counting sends.
	if mode == notificationmodel.EmailModeDaily {
		if !validEmailTimeZone(timeZone) {
			timeZone = notificationmodel.DefaultEmailTimeZone
		}
		nextSlot, err := nextDailyRunAt(now, timeZone, dailyHour)
		if err != nil {
			nextSlot = now.Add(24 * time.Hour)
		}
		nextAt = &nextSlot
		switch outcome.kind {
		case "sent":
			sinceAt = &outcome.latestAt
		case "skipped":
			if outcome.advance {
				sinceAt = &now
			}
		case "failed":
			delay := jobrunner.RetryDelay(notificationMailRetryBase, notificationMailRetryLimit, max(0, job.attempts-1))
			nextRetry := now.Add(delay)
			if !(outcome.renderErr && job.attempts >= notificationMailMaxRenderAttempts) && nextRetry.Before(nextSlot) {
				nextAt = &nextRetry
				resetAttempts = false
			} else if outcome.renderErr {
				sinceAt = &now
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE member_notification_preferences
		SET email_daily_next_at = COALESCE($4, email_daily_next_at),
			email_since_at = CASE WHEN $5::timestamptz IS NOT NULL
				THEN GREATEST(COALESCE(email_since_at, '-infinity'::timestamptz), $5::timestamptz)
				ELSE email_since_at END,
			email_daily_attempts = CASE WHEN $6 THEN 0 ELSE email_daily_attempts END,
			email_daily_lease_token = NULL,
			email_daily_lease_expires_at = NULL,
			email_sent_count = CASE WHEN $7::date IS NULL THEN email_sent_count
				WHEN email_sent_day = $7::date THEN email_sent_count + 1 ELSE 1 END,
			email_sent_day = COALESCE($7::date, email_sent_day)
		WHERE (tenant_id, member_id, email_daily_lease_token) = ($1, $2, $3::uuid)
			AND email_daily_lease_expires_at > clock_timestamp()`,
		job.tenantID, job.memberID, job.token, nextAt, sinceAt, resetAttempts, sentDay)
	return err
}

func settleInstantMailTx(ctx context.Context, tx *sql.Tx, job notificationMailLease, now time.Time, outcome notificationMailOutcome) error {
	if outcome.kind == "sent" {
		res, err := tx.ExecContext(ctx, `UPDATE member_notification_mail_deliveries
			SET status = 'sent', target_latest_at = $4, sent_latest_at = $4, sent_at = $5,
				next_attempt_at = NULL, lease_token = NULL, lease_expires_at = NULL, failure_reason = NULL
			WHERE (tenant_id, notification_id, lease_token) = ($1, $2, $3::uuid)
				AND status = 'leased' AND lease_expires_at > clock_timestamp()`,
			job.tenantID, job.notificationID, job.token, outcome.latestAt, now)
		if err != nil {
			return err
		}
		if count, err := res.RowsAffected(); err != nil || count == 0 {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE member_notification_preferences
			SET email_sent_count = CASE WHEN email_sent_day = $3::date THEN email_sent_count + 1 ELSE 1 END,
				email_sent_day = $3::date
			WHERE (tenant_id, member_id) = ($1, $2)`,
			job.tenantID, job.memberID, outcome.memberDay)
		return err
	}

	status, reason := "skipped", outcome.reason
	var nextAttempt *time.Time
	switch outcome.kind {
	case "skipped":
		if outcome.giveUp {
			status = "failed"
		}
	case "failed":
		delay := jobrunner.RetryDelay(notificationMailRetryBase, notificationMailRetryLimit, max(0, job.attempts-1))
		nextRetry := now.Add(delay)
		switch {
		case outcome.renderErr && job.attempts >= notificationMailMaxRenderAttempts:
			status, reason = "failed", "render_error"
		case !nextRetry.Before(outcome.latestAt.Add(notificationMailInstantMaxAge)):
			status, reason = "failed", "expired"
		default:
			status, nextAttempt, reason = "retrying", &nextRetry, "smtp_error"
			if outcome.renderErr {
				reason = "render_error"
			}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE member_notification_mail_deliveries
		SET status = $4, next_attempt_at = $5, lease_token = NULL, lease_expires_at = NULL, failure_reason = $6
		WHERE (tenant_id, notification_id, lease_token) = ($1, $2, $3::uuid)
			AND status = 'leased' AND lease_expires_at > clock_timestamp()`,
		job.tenantID, job.notificationID, job.token, status, nextAttempt, reason)
	return err
}

func formatInstantNotificationMail(orgName string, item notificationbiz.MemberNotification, workItemTemplate, baseOrigin string) (string, string) {
	title := smtpmail.SanitizeHeaderText(notificationMailTitle(item))
	if title == "" {
		title = "新的未读通知"
	}
	org := smtpmail.SanitizeHeaderText(orgName)
	subject := truncateRunes(title, notificationMailMaxSubjectRunes)
	if org != "" {
		subject = truncateRunes("["+org+"] "+title, notificationMailMaxSubjectRunes)
	}

	var body strings.Builder
	writeLine := func(line string) { body.WriteString(line); body.WriteString("\r\n") }
	writeLine("您好：\r\n")
	writeLine(title)
	if c := item.Content; c != nil {
		if c.WorkItem != nil {
			if code := smtpmail.SanitizeHeaderText(c.WorkItem.DisplayCode); code != "" {
				writeLine("工作项编号：" + code)
			}
		}
		if sc := c.StatusChange; sc != nil {
			prev, curr := sc.PreviousStatusName, sc.StatusName
			if prev == "" {
				prev = sc.PreviousStatus
			}
			if curr == "" {
				curr = sc.Status
			}
			if prev != "" && curr != "" {
				writeLine("状态变更：" + smtpmail.SanitizeHeaderText(prev) + " -> " + smtpmail.SanitizeHeaderText(curr))
			}
		}
		if c.Due != nil && c.Due.DueDate != "" {
			writeLine("截止日期：" + smtpmail.SanitizeHeaderText(c.Due.DueDate))
		}
		for _, paragraph := range c.Paragraphs {
			if line := smtpmail.SanitizeHeaderText(paragraph); line != "" {
				writeLine("\r\n" + line)
			}
		}
		for _, field := range c.Fields {
			if label := smtpmail.SanitizeHeaderText(field.Label); label != "" {
				writeLine(label + "：" + smtpmail.SanitizeHeaderText(field.Value))
			}
		}
	}
	if link := notificationMailItemURL(workItemTemplate, baseOrigin, item); link != "" {
		writeLine("\r\n查看详情：\r\n" + link)
	}
	appendNotificationMailOptOut(&body, baseOrigin)
	return subject, body.String()
}

func formatDailyNotificationMail(orgName string, items []notificationbiz.MemberNotification, totalCount int, workItemTemplate, baseOrigin string) (string, string) {
	org := smtpmail.SanitizeHeaderText(orgName)
	subject := fmt.Sprintf("每日未读通知汇总（%d 条）", totalCount)
	if org != "" {
		subject = truncateRunes(fmt.Sprintf("[%s] %s", org, subject), notificationMailMaxSubjectRunes)
	}

	var body strings.Builder
	body.WriteString(fmt.Sprintf("您好：\r\n\r\n您有 %d 条新的未读通知：\r\n\r\n", totalCount))
	limit := min(len(items), notificationMailDailyDigestMax)
	for i := range limit {
		title := smtpmail.SanitizeHeaderText(notificationMailTitle(items[i]))
		if title == "" {
			title = "新的未读通知"
		}
		body.WriteString(fmt.Sprintf("%d. %s", i+1, title))
		if link := notificationMailItemURL(workItemTemplate, baseOrigin, items[i]); link != "" {
			body.WriteString(" ")
			body.WriteString(link)
		}
		body.WriteString("\r\n")
	}
	if totalCount > limit {
		body.WriteString(fmt.Sprintf("\r\n还有 %d 条未读通知，请前往站内通知中心查看。\r\n", totalCount-limit))
	}
	appendNotificationMailOptOut(&body, baseOrigin)
	return subject, body.String()
}

func appendNotificationMailOptOut(body *strings.Builder, baseOrigin string) {
	body.WriteString("\r\n如需调整或关闭邮件通知，请在系统「通知偏好设置」中修改")
	if baseOrigin != "" {
		body.WriteString("：")
		body.WriteString(baseOrigin)
	}
	body.WriteString("。\r\n")
}

func notificationMailTitle(item notificationbiz.MemberNotification) string {
	if item.Content != nil && strings.TrimSpace(item.Content.Title) != "" {
		return item.Content.Title
	}
	switch item.Kind {
	case "space_access_review":
		if item.TriggerActor != nil && strings.TrimSpace(item.TriggerActor.Name) != "" {
			return item.TriggerActor.Name + " 申请加入空间"
		}
		return "新的空间加入申请等待审批"
	case "space_access_result":
		switch item.Status {
		case "approved":
			return "你的空间加入申请已通过"
		case "rejected":
			return "你的空间加入申请未通过"
		default:
			return "你的空间加入申请状态已更新"
		}
	case "project_access_review":
		if !item.Actionable {
			return "项目访问申请状态已更新"
		}
		if item.TriggerActor != nil && strings.TrimSpace(item.TriggerActor.Name) != "" {
			return item.TriggerActor.Name + " 申请访问项目"
		}
		return "新的项目访问申请等待审批"
	case "project_access_result":
		switch item.Status {
		case "approved":
			return "你的项目访问申请已通过"
		case "rejected":
			return "你的项目访问申请未通过"
		default:
			return "你的项目访问申请已关闭"
		}
	default:
		return "新的未读通知"
	}
}

func notificationMailItemURL(workItemTemplate, baseOrigin string, item notificationbiz.MemberNotification) string {
	if workItemTemplate != "" {
		if item.Content != nil && item.Content.Link != nil && item.Content.Link.ProjectID != "" && item.Content.Link.WorkItemID != "" {
			return notificationmodel.WorkItemURL(workItemTemplate, item.Content.Link.ProjectID, item.Content.Link.WorkItemID)
		}
		if item.Kind != followerNotificationKind && item.ProjectID != "" && item.RecordID != "" {
			return notificationmodel.WorkItemURL(workItemTemplate, item.ProjectID, item.RecordID)
		}
	}
	if baseOrigin != "" {
		if item.Content != nil && item.Content.DigestURL != "" {
			return baseOrigin + item.Content.DigestURL
		}
		return baseOrigin
	}
	return ""
}

func truncateRunes(value string, maxRunes int) string {
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}
