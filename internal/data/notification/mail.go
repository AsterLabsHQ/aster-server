package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
)

const (
	notificationMailQueueName         = jobs.DeliveryQueue("notification_mail")
	notificationMailCandidatesPerPoll = 16
	notificationMailTenantLimit       = jobs.DeliveryTenantLimit
	notificationMailLeaseSeconds      = 45
	notificationMailRetryBase         = 5 * time.Second
	notificationMailRetryLimit        = 2 * time.Minute
	notificationMailInstantMaxAge     = 24 * time.Hour
	notificationMailDailyLimit        = 100
	notificationMailDailyDigestMax    = 50
	notificationMailMaxSubjectRunes   = 120
)

// MailSender delivers plain-text personal notification e-mails.
type MailSender interface {
	SendPlainText(ctx context.Context, to, subject, body string) error
}

type notificationMailLease struct {
	daily          bool
	tenantID       string
	memberID       string
	notificationID string
	token          uuid.UUID
	attempts       int
	targetLatestAt time.Time
	dailyDueAt     time.Time
	dailyCursorAt  *time.Time
	leaseExpiresAt time.Time
}

type notificationMailDispatch struct {
	to        string
	subject   string
	body      string
	latestAt  time.Time
	memberDay string
	timeZone  string
	dailyHour int
}

type notificationMailSkip struct {
	reason        string
	expired       bool
	advanceCursor bool
	timeZone      string
	dailyHour     int
}

const notificationMailInflightCTE = `WITH inflight_entries AS MATERIALIZED (
	SELECT tenant_id, recipient_member_id AS member_id
	FROM member_notification_mail_deliveries
	WHERE status = 'leased' AND lease_expires_at > $1::timestamptz
	UNION ALL
	SELECT tenant_id, member_id
	FROM member_notification_preferences
	WHERE email_daily_lease_token IS NOT NULL AND email_daily_lease_expires_at > $1::timestamptz
),
inflight_tenants AS MATERIALIZED (
	SELECT tenant_id, count(*) AS cnt
	FROM inflight_entries
	GROUP BY tenant_id
)`

const notificationMailTenantInflightCTE = `WITH inflight_entries AS MATERIALIZED (
	SELECT tenant_id, recipient_member_id AS member_id
	FROM member_notification_mail_deliveries
	WHERE tenant_id = $1 AND status = 'leased' AND lease_expires_at > $2::timestamptz
	UNION ALL
	SELECT tenant_id, member_id
	FROM member_notification_preferences
	WHERE tenant_id = $1 AND email_daily_lease_token IS NOT NULL AND email_daily_lease_expires_at > $2::timestamptz
)`

const selectReadyNotificationMailTenantSQL = notificationMailInflightCTE + `,
ready_tenants AS (
	SELECT pref.tenant_id
	FROM member_notification_preferences pref
	WHERE pref.email_mode = 'daily'
		AND pref.email_daily_next_at IS NOT NULL
		AND pref.email_daily_next_at <= $1::timestamptz
		AND (pref.email_daily_lease_expires_at IS NULL OR pref.email_daily_lease_expires_at <= $1::timestamptz)
		AND NOT (pref.tenant_id = ANY($2::text[]))
		AND NOT EXISTS (
			SELECT 1 FROM inflight_entries ie
			WHERE (ie.tenant_id, ie.member_id) = (pref.tenant_id, pref.member_id)
		)
		AND COALESCE((SELECT it.cnt FROM inflight_tenants it WHERE it.tenant_id = pref.tenant_id), 0) < $3
	UNION
	SELECT d.tenant_id
	FROM member_notification_mail_deliveries d
	WHERE ((d.status = 'retrying' AND d.next_attempt_at <= $1::timestamptz)
			OR (d.status = 'leased' AND d.lease_expires_at <= $1::timestamptz))
		AND NOT (d.tenant_id = ANY($2::text[]))
		AND NOT EXISTS (
			SELECT 1 FROM inflight_entries ie
			WHERE (ie.tenant_id, ie.member_id) = (d.tenant_id, d.recipient_member_id)
		)
		AND COALESCE((SELECT it.cnt FROM inflight_tenants it WHERE it.tenant_id = d.tenant_id), 0) < $3
	UNION
	SELECT n.tenant_id
	FROM member_notifications n
	JOIN member_notification_preferences pref
		ON (pref.tenant_id, pref.member_id) = (n.tenant_id, n.recipient_member_id)
	LEFT JOIN member_notification_mail_deliveries d
		ON (d.tenant_id, d.notification_id) = (n.tenant_id, n.id)
	WHERE pref.email_mode = 'instant'
		AND n.read_at IS NULL
		AND n.latest_at > $1::timestamptz - interval '24 hours'
		AND n.latest_at <= $1::timestamptz - interval '2 minutes'
		AND NOT (n.tenant_id = ANY($2::text[]))
		AND (
			d.notification_id IS NULL
			OR (
				d.status IN ('sent', 'skipped', 'failed')
				AND n.latest_at > d.target_latest_at
				AND (d.sent_at IS NULL OR d.sent_at <= $1::timestamptz - interval '10 minutes')
			)
		)
		AND NOT EXISTS (
			SELECT 1 FROM inflight_entries ie
			WHERE (ie.tenant_id, ie.member_id) = (n.tenant_id, n.recipient_member_id)
		)
		AND COALESCE((SELECT it.cnt FROM inflight_tenants it WHERE it.tenant_id = n.tenant_id), 0) < $3
)
SELECT ready.tenant_id
FROM ready_tenants ready
LEFT JOIN LATERAL (
	SELECT d.last_attempt_at
	FROM member_notification_mail_deliveries d
	WHERE d.tenant_id = ready.tenant_id AND d.last_attempt_at IS NOT NULL
	ORDER BY d.last_attempt_at DESC
	LIMIT 1
) recent_instant ON true
LEFT JOIN LATERAL (
	SELECT p.email_daily_last_attempt_at
	FROM member_notification_preferences p
	WHERE p.tenant_id = ready.tenant_id AND p.email_daily_last_attempt_at IS NOT NULL
	ORDER BY p.email_daily_last_attempt_at DESC
	LIMIT 1
) recent_daily ON true
ORDER BY GREATEST(
	COALESCE(recent_instant.last_attempt_at, '-infinity'::timestamptz),
	COALESCE(recent_daily.email_daily_last_attempt_at, '-infinity'::timestamptz)
), ready.tenant_id COLLATE "C"
LIMIT 1`

const claimDailyNotificationMailSQL = notificationMailTenantInflightCTE + `,
due AS MATERIALIZED (
	SELECT pref.tenant_id, pref.member_id
	FROM member_notification_preferences pref
	WHERE pref.tenant_id = $1
		AND pref.email_mode = 'daily'
		AND pref.email_daily_next_at IS NOT NULL
		AND pref.email_daily_next_at <= $2::timestamptz
		AND (pref.email_daily_lease_expires_at IS NULL OR pref.email_daily_lease_expires_at <= $2::timestamptz)
		AND (SELECT count(*) FROM inflight_entries) < $3
		AND NOT EXISTS (
			SELECT 1 FROM inflight_entries ie
			WHERE (ie.tenant_id, ie.member_id) = (pref.tenant_id, pref.member_id)
		)
	ORDER BY pref.email_daily_next_at, pref.member_id COLLATE "C"
	LIMIT 1
	FOR UPDATE OF pref SKIP LOCKED
)
UPDATE member_notification_preferences pref
SET email_daily_lease_token = $4::uuid,
	email_daily_lease_expires_at = $2::timestamptz + $5::integer * interval '1 second',
	email_daily_attempts = pref.email_daily_attempts + 1,
	email_daily_last_attempt_at = $2::timestamptz
FROM due
WHERE (pref.tenant_id, pref.member_id) = (due.tenant_id, due.member_id)
RETURNING pref.tenant_id, pref.member_id, pref.email_daily_next_at,
	pref.email_daily_cursor_at, pref.email_daily_attempts, pref.email_daily_lease_expires_at`

const claimRetryingInstantMailSQL = notificationMailTenantInflightCTE + `,
due AS MATERIALIZED (
	SELECT d.tenant_id, d.notification_id
	FROM member_notification_mail_deliveries d
	WHERE d.tenant_id = $1
		AND ((d.status = 'retrying' AND d.next_attempt_at <= $2::timestamptz)
			OR (d.status = 'leased' AND d.lease_expires_at <= $2::timestamptz))
		AND (SELECT count(*) FROM inflight_entries) < $3
		AND NOT EXISTS (
			SELECT 1 FROM inflight_entries ie
			WHERE (ie.tenant_id, ie.member_id) = (d.tenant_id, d.recipient_member_id)
		)
	ORDER BY COALESCE(d.next_attempt_at, d.lease_expires_at), d.notification_id COLLATE "C"
	LIMIT 1
	FOR UPDATE OF d SKIP LOCKED
)
UPDATE member_notification_mail_deliveries d
SET status = 'leased',
	attempts = d.attempts + 1,
	next_attempt_at = NULL,
	lease_token = $4::uuid,
	lease_expires_at = $2::timestamptz + $5::integer * interval '1 second',
	last_attempt_at = $2::timestamptz
FROM due
WHERE (d.tenant_id, d.notification_id) = (due.tenant_id, due.notification_id)
RETURNING d.tenant_id, d.notification_id, d.recipient_member_id,
	d.target_latest_at, d.attempts, d.lease_expires_at`

const claimFreshInstantMailSQL = notificationMailTenantInflightCTE + `,
candidate AS MATERIALIZED (
	SELECT n.tenant_id, n.id AS notification_id, n.recipient_member_id, n.latest_at
	FROM member_notifications n
	JOIN member_notification_preferences pref
		ON (pref.tenant_id, pref.member_id) = (n.tenant_id, n.recipient_member_id)
	LEFT JOIN member_notification_mail_deliveries d
		ON (d.tenant_id, d.notification_id) = (n.tenant_id, n.id)
	WHERE n.tenant_id = $1
		AND pref.email_mode = 'instant'
		AND n.read_at IS NULL
		AND n.latest_at > $2::timestamptz - interval '24 hours'
		AND n.latest_at <= $2::timestamptz - interval '2 minutes'
		AND (
			d.notification_id IS NULL
			OR (
				d.status IN ('sent', 'skipped', 'failed')
				AND n.latest_at > d.target_latest_at
				AND (d.sent_at IS NULL OR d.sent_at <= $2::timestamptz - interval '10 minutes')
			)
		)
		AND (SELECT count(*) FROM inflight_entries) < $3
		AND NOT EXISTS (
			SELECT 1 FROM inflight_entries ie
			WHERE (ie.tenant_id, ie.member_id) = (n.tenant_id, n.recipient_member_id)
		)
	ORDER BY n.latest_at ASC, n.id COLLATE "C"
	LIMIT 1
	FOR UPDATE OF n SKIP LOCKED
)
INSERT INTO member_notification_mail_deliveries (
	tenant_id, notification_id, recipient_member_id,
	status, target_latest_at, attempts, lease_token, lease_expires_at, last_attempt_at
)
SELECT c.tenant_id, c.notification_id, c.recipient_member_id,
	'leased', c.latest_at, 1, $4::uuid,
	$2::timestamptz + $5::integer * interval '1 second', $2::timestamptz
FROM candidate c
ON CONFLICT (tenant_id, notification_id) DO UPDATE
SET status = 'leased',
	target_latest_at = EXCLUDED.target_latest_at,
	attempts = 1,
	next_attempt_at = NULL,
	lease_token = EXCLUDED.lease_token,
	lease_expires_at = EXCLUDED.lease_expires_at,
	last_attempt_at = EXCLUDED.last_attempt_at,
	failure_reason = NULL
WHERE member_notification_mail_deliveries.status IN ('sent', 'skipped', 'failed')
	AND EXCLUDED.target_latest_at > member_notification_mail_deliveries.target_latest_at
RETURNING tenant_id, notification_id, recipient_member_id,
	target_latest_at, attempts, lease_expires_at`

const notificationMailMemberStateSQL = `SELECT t.name,
	COALESCE(
		m.kind = 'human' AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status = 'active'
		AND NOT EXISTS (
			SELECT 1 FROM account_passwords ap
			WHERE ap.user_id = u.id AND ap.locked_until > $3::timestamptz
		),
		false
	),
	COALESCE((
		SELECT c.normalized_value
		FROM account_contacts c
		WHERE c.user_id = u.id AND c.kind = 'email' AND c.verified_at IS NOT NULL
		ORDER BY c.verified_at ASC, c.normalized_value COLLATE "C" ASC
		LIMIT 1
	), ''),
	pref.email_mode, to_jsonb(pref.email_kinds), to_jsonb(pref.muted_kinds), to_jsonb(pref.muted_project_ids),
	pref.email_time_zone, pref.email_daily_hour,
	COALESCE(to_char(pref.email_sent_day, 'YYYY-MM-DD'), ''), pref.email_sent_count
FROM member_notification_preferences pref
JOIN tenants t ON t.id = pref.tenant_id
JOIN tenant_members m ON (m.tenant_id, m.id) = (pref.tenant_id, pref.member_id)
LEFT JOIN users u ON u.id = m.user_id
WHERE (pref.tenant_id, pref.member_id) = ($1, $2)`

const notificationMailPreferenceFilterSQL = ` AND notification.read_at IS NULL
	AND NOT (notification.kind = ANY($4::text[]))
	AND (notification_project.id IS NULL
		OR notification.kind IN ('comment_mention', 'space_access_review', 'agent_question')
		OR NOT (notification_project.id = ANY($5::text[])))
	AND (cardinality($6::text[]) = 0 OR notification.kind = ANY($6::text[]))`

// DeliverNextNotificationMail claims and sends one due personal notification
// e-mail (instant or daily digest). Without a sender it stays idle.
func (s *Service) DeliverNextNotificationMail(ctx context.Context, sender MailSender) (bool, error) {
	return s.DeliverNextNotificationMailAt(ctx, sender, clock.System().Now())
}

// DeliverNextNotificationMailAt runs one delivery step at the supplied instant.
func (s *Service) DeliverNextNotificationMailAt(ctx context.Context, sender MailSender, now time.Time) (bool, error) {
	if sender == nil {
		return false, nil
	}
	now = now.UTC()
	job, err := s.claimNextNotificationMail(ctx, now)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dispatch, skip, err := s.prepareNotificationMail(ctx, job, now)
	if err != nil {
		return true, errors.Join(err, s.settleNotificationMailFailure(ctx, job, now, notificationmodel.DefaultEmailTimeZone, notificationmodel.DefaultEmailDailyHour, job.targetLatestAt))
	}
	if skip != nil {
		return true, s.settleNotificationMailSkip(ctx, job, now, *skip)
	}
	if dispatch == nil {
		return true, nil
	}
	if sendErr := sender.SendPlainText(ctx, dispatch.to, dispatch.subject, dispatch.body); sendErr != nil {
		safeErr := smtpmail.SanitizeError(ctx, sendErr)
		return true, errors.Join(safeErr, s.settleNotificationMailFailure(ctx, job, now, dispatch.timeZone, dispatch.dailyHour, dispatch.latestAt))
	}
	return true, s.settleNotificationMailSuccess(ctx, job, now, *dispatch)
}

func (s *Service) claimNextNotificationMail(ctx context.Context, now time.Time) (notificationMailLease, error) {
	claimCtx, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	skipped := make([]string, 0)
	for range notificationMailCandidatesPerPoll {
		var tenantID string
		var job notificationMailLease
		err := s.tx.ReadWrite(claimCtx, func(tx *sql.Tx) error {
			err := tx.QueryRowContext(claimCtx, selectReadyNotificationMailTenantSQL,
				now, skipped, notificationMailTenantLimit).Scan(&tenantID)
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
		if err != nil || job.token != uuid.Nil {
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
	token, err := platformid.NewUUIDv7()
	if err != nil {
		return notificationMailLease{}, err
	}
	var job notificationMailLease
	var cursor sql.NullTime
	err = tx.QueryRowContext(ctx, claimDailyNotificationMailSQL,
		tenantID, now, notificationMailTenantLimit, token, notificationMailLeaseSeconds).
		Scan(&job.tenantID, &job.memberID, &job.dailyDueAt, &cursor, &job.attempts, &job.leaseExpiresAt)
	if err == nil {
		job.daily = true
		job.token = token
		job.dailyDueAt = job.dailyDueAt.UTC()
		job.leaseExpiresAt = job.leaseExpiresAt.UTC()
		if cursor.Valid {
			t := cursor.Time.UTC()
			job.dailyCursorAt = &t
		}
		return job, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return notificationMailLease{}, err
	}

	err = tx.QueryRowContext(ctx, claimRetryingInstantMailSQL,
		tenantID, now, notificationMailTenantLimit, token, notificationMailLeaseSeconds).
		Scan(&job.tenantID, &job.notificationID, &job.memberID, &job.targetLatestAt, &job.attempts, &job.leaseExpiresAt)
	if err == nil {
		job.token = token
		job.targetLatestAt = job.targetLatestAt.UTC()
		job.leaseExpiresAt = job.leaseExpiresAt.UTC()
		return job, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return notificationMailLease{}, err
	}

	err = tx.QueryRowContext(ctx, claimFreshInstantMailSQL,
		tenantID, now, notificationMailTenantLimit, token, notificationMailLeaseSeconds).
		Scan(&job.tenantID, &job.notificationID, &job.memberID, &job.targetLatestAt, &job.attempts, &job.leaseExpiresAt)
	if err != nil {
		return notificationMailLease{}, err
	}
	job.token = token
	job.targetLatestAt = job.targetLatestAt.UTC()
	job.leaseExpiresAt = job.leaseExpiresAt.UTC()
	return job, nil
}

type notificationMailMemberState struct {
	orgName         string
	active          bool
	email           string
	mode            string
	emailKinds      []string
	mutedKinds      []string
	mutedProjectIDs []string
	timeZone        string
	dailyHour       int
	sentDay         string
	sentCount       int
}

func (s *Service) prepareNotificationMail(ctx context.Context, job notificationMailLease, now time.Time) (*notificationMailDispatch, *notificationMailSkip, error) {
	tx, err := s.tx.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	actor, err := authz.NewMemberSubject(job.tenantID, job.memberID)
	if err != nil {
		return nil, &notificationMailSkip{reason: "member_inactive", timeZone: notificationmodel.DefaultEmailTimeZone, dailyHour: notificationmodel.DefaultEmailDailyHour}, nil
	}
	var state notificationMailMemberState
	var emailKindsRaw, mutedKindsRaw, mutedProjectsRaw []byte
	err = tx.QueryRowContext(ctx, notificationMailMemberStateSQL, job.tenantID, job.memberID, now).
		Scan(&state.orgName, &state.active, &state.email, &state.mode,
			&emailKindsRaw, &mutedKindsRaw, &mutedProjectsRaw,
			&state.timeZone, &state.dailyHour, &state.sentDay, &state.sentCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &notificationMailSkip{reason: "member_inactive", timeZone: notificationmodel.DefaultEmailTimeZone, dailyHour: notificationmodel.DefaultEmailDailyHour}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if err := errors.Join(
		json.Unmarshal(emailKindsRaw, &state.emailKinds),
		json.Unmarshal(mutedKindsRaw, &state.mutedKinds),
		json.Unmarshal(mutedProjectsRaw, &state.mutedProjectIDs),
	); err != nil {
		return nil, nil, err
	}
	if state.emailKinds == nil {
		state.emailKinds = []string{}
	}
	if state.mutedKinds == nil {
		state.mutedKinds = []string{}
	}
	if state.mutedProjectIDs == nil {
		state.mutedProjectIDs = []string{}
	}
	if !validEmailTimeZone(state.timeZone) {
		state.timeZone = notificationmodel.DefaultEmailTimeZone
	}

	skip := func(reason string) (*notificationMailDispatch, *notificationMailSkip, error) {
		return nil, &notificationMailSkip{reason: reason, timeZone: state.timeZone, dailyHour: state.dailyHour}, nil
	}
	if job.daily && state.mode != notificationmodel.EmailModeDaily {
		return skip("mode_changed")
	}
	if !job.daily && state.mode != notificationmodel.EmailModeInstant {
		return skip("mode_changed")
	}
	if !state.active {
		return skip("member_inactive")
	}
	if s.collaborators.Inbox.Authorize != nil {
		if _, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationReadPermission); err != nil {
			if _, ok := errs.As(err); ok {
				return skip("member_inactive")
			}
			return nil, nil, err
		}
	}
	if state.email == "" {
		return skip("no_verified_email")
	}
	loc, err := time.LoadLocation(state.timeZone)
	if err != nil {
		loc = time.UTC
	}
	memberDay := now.In(loc).Format("2006-01-02")
	if state.sentDay == memberDay && state.sentCount >= notificationMailDailyLimit {
		return nil, &notificationMailSkip{
			reason:        "daily_limit",
			advanceCursor: job.daily,
			timeZone:      state.timeZone,
			dailyHour:     state.dailyHour,
		}, nil
	}

	workItemTemplate, baseOrigin, err := s.notificationMailLinks(ctx, tx, job.tenantID)
	if err != nil {
		return nil, nil, err
	}

	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`

	if !job.daily {
		if !job.targetLatestAt.After(now.Add(-notificationMailInstantMaxAge)) {
			return nil, &notificationMailSkip{reason: "expired", expired: true, timeZone: state.timeZone, dailyHour: state.dailyHour}, nil
		}
		item, err := scanMemberNotification(tx.QueryRowContext(ctx,
			`SELECT `+memberNotificationColumns+memberNotificationFrom+` WHERE `+visibility+
				` AND notification.id = $3`+notificationMailPreferenceFilterSQL,
			job.tenantID, job.memberID, job.notificationID, state.mutedKinds, state.mutedProjectIDs, state.emailKinds))
		if errors.Is(err, sql.ErrNoRows) {
			return skip("not_eligible")
		}
		if err != nil {
			return nil, nil, err
		}
		if !item.LatestAt.After(now.Add(-notificationMailInstantMaxAge)) {
			return nil, &notificationMailSkip{reason: "expired", expired: true, timeZone: state.timeZone, dailyHour: state.dailyHour}, nil
		}
		items := []notificationbiz.MemberNotification{item}
		if err := s.renderMemberNotificationsWithoutActions(ctx, tx, actor, items); err != nil {
			return nil, nil, err
		}
		subject, body := formatInstantNotificationMail(state.orgName, items[0], workItemTemplate, baseOrigin)
		if err := tx.Commit(); err != nil {
			return nil, nil, err
		}
		return &notificationMailDispatch{
			to:        state.email,
			subject:   subject,
			body:      body,
			latestAt:  items[0].LatestAt,
			memberDay: memberDay,
			timeZone:  state.timeZone,
			dailyHour: state.dailyHour,
		}, nil, nil
	}

	var totalCount int
	var maxLatestAt sql.NullTime
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*), MAX(notification.latest_at)`+memberNotificationFrom+` WHERE `+visibility+
			` AND ($3::timestamptz IS NULL OR notification.latest_at > $3::timestamptz)`+
			` AND notification.latest_at <= $7::timestamptz`+notificationMailPreferenceFilterSQL,
		job.tenantID, job.memberID, job.dailyCursorAt, state.mutedKinds, state.mutedProjectIDs, state.emailKinds, now).
		Scan(&totalCount, &maxLatestAt); err != nil {
		return nil, nil, err
	}
	if totalCount == 0 || !maxLatestAt.Valid {
		return skip("no_notices")
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT `+memberNotificationColumns+memberNotificationFrom+` WHERE `+visibility+
			` AND ($3::timestamptz IS NULL OR notification.latest_at > $3::timestamptz)`+
			` AND notification.latest_at <= $7::timestamptz`+notificationMailPreferenceFilterSQL+
			` ORDER BY notification.latest_at DESC, notification.id DESC LIMIT $8`,
		job.tenantID, job.memberID, job.dailyCursorAt, state.mutedKinds, state.mutedProjectIDs, state.emailKinds, now, notificationMailDailyDigestMax)
	if err != nil {
		return nil, nil, err
	}
	items, err := platformdb.ScanRows(rows, scanMemberNotification)
	if err != nil {
		return nil, nil, err
	}
	if len(items) == 0 {
		return skip("no_notices")
	}
	if err := s.renderMemberNotificationsWithoutActions(ctx, tx, actor, items); err != nil {
		return nil, nil, err
	}
	subject, body := formatDailyNotificationMail(state.orgName, items, totalCount, workItemTemplate, baseOrigin)
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &notificationMailDispatch{
		to:        state.email,
		subject:   subject,
		body:      body,
		latestAt:  maxLatestAt.Time.UTC(),
		memberDay: memberDay,
		timeZone:  state.timeZone,
		dailyHour: state.dailyHour,
	}, nil, nil
}

func (s *Service) notificationMailLinks(ctx context.Context, tx *sql.Tx, tenantID string) (string, string, error) {
	if s.channels.workItemURL != "" {
		workItemTemplate, err := s.channels.workItemTemplate(ctx, tx, tenantID)
		if err != nil {
			return "", "", err
		}
		origin := notificationmodel.MetricDigestBaseURL(workItemTemplate)
		if origin == "" {
			if parsed, err := url.Parse(notificationmodel.WorkItemURL(workItemTemplate, "project", "record")); err == nil &&
				(parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" {
				origin = parsed.Scheme + "://" + parsed.Host
			}
		}
		return workItemTemplate, origin, nil
	}
	if s.channels.organizationOrigin != nil {
		origin, err := s.channels.organizationOrigin(ctx, tx, tenantID)
		if err != nil {
			return "", "", err
		}
		return "", origin, nil
	}
	return "", "", nil
}

func (s *Service) settleNotificationMailSuccess(attemptCtx context.Context, job notificationMailLease, now time.Time, dispatch notificationMailDispatch) error {
	ctx, cancel := jobrunner.SettlementContext(attemptCtx)
	defer cancel()
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if job.daily {
			nextAt, err := nextDailyRunAt(now, dispatch.timeZone, dispatch.dailyHour)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE member_notification_preferences
				SET email_daily_next_at = $4,
					email_daily_cursor_at = GREATEST(COALESCE(email_daily_cursor_at, '-infinity'::timestamptz), $5::timestamptz),
					email_daily_attempts = 0,
					email_daily_lease_token = NULL,
					email_daily_lease_expires_at = NULL,
					email_sent_count = CASE WHEN email_sent_day = $6::date THEN email_sent_count + 1 ELSE 1 END,
					email_sent_day = $6::date
				WHERE (tenant_id, member_id, email_daily_lease_token) = ($1, $2, $3)`,
				job.tenantID, job.memberID, job.token, nextAt, dispatch.latestAt, dispatch.memberDay)
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE member_notification_mail_deliveries
			SET status = 'sent',
				target_latest_at = $4,
				sent_latest_at = $4,
				sent_at = $5,
				next_attempt_at = NULL,
				lease_token = NULL,
				lease_expires_at = NULL,
				failure_reason = NULL
			WHERE (tenant_id, notification_id, lease_token) = ($1, $2, $3) AND status = 'leased'`,
			job.tenantID, job.notificationID, job.token, dispatch.latestAt, now)
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err != nil || count == 0 {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE member_notification_preferences
			SET email_sent_count = CASE WHEN email_sent_day = $3::date THEN email_sent_count + 1 ELSE 1 END,
				email_sent_day = $3::date
			WHERE (tenant_id, member_id) = ($1, $2)`,
			job.tenantID, job.memberID, dispatch.memberDay)
		return err
	})
}

func (s *Service) settleNotificationMailSkip(attemptCtx context.Context, job notificationMailLease, now time.Time, skip notificationMailSkip) error {
	ctx, cancel := jobrunner.SettlementContext(attemptCtx)
	defer cancel()
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if job.daily {
			if skip.reason == "mode_changed" {
				_, err := tx.ExecContext(ctx, `UPDATE member_notification_preferences
					SET email_daily_attempts = 0,
						email_daily_lease_token = NULL,
						email_daily_lease_expires_at = NULL
					WHERE (tenant_id, member_id, email_daily_lease_token) = ($1, $2, $3)`,
					job.tenantID, job.memberID, job.token)
				return err
			}
			nextAt, err := nextDailyRunAt(now, skip.timeZone, skip.dailyHour)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE member_notification_preferences
				SET email_daily_next_at = $4,
					email_daily_cursor_at = CASE WHEN $5
						THEN GREATEST(COALESCE(email_daily_cursor_at, '-infinity'::timestamptz), $6::timestamptz)
						ELSE email_daily_cursor_at END,
					email_daily_attempts = 0,
					email_daily_lease_token = NULL,
					email_daily_lease_expires_at = NULL
				WHERE (tenant_id, member_id, email_daily_lease_token) = ($1, $2, $3)`,
				job.tenantID, job.memberID, job.token, nextAt, skip.advanceCursor, now)
			return err
		}
		status := "skipped"
		if skip.expired {
			status = "failed"
		}
		_, err := tx.ExecContext(ctx, `UPDATE member_notification_mail_deliveries
			SET status = $4,
				next_attempt_at = NULL,
				lease_token = NULL,
				lease_expires_at = NULL,
				failure_reason = $5
			WHERE (tenant_id, notification_id, lease_token) = ($1, $2, $3) AND status = 'leased'`,
			job.tenantID, job.notificationID, job.token, status, skip.reason)
		return err
	})
}

func (s *Service) settleNotificationMailFailure(attemptCtx context.Context, job notificationMailLease, now time.Time, timeZone string, dailyHour int, noticeLatestAt time.Time) error {
	ctx, cancel := jobrunner.SettlementContext(attemptCtx)
	defer cancel()
	delay := jobrunner.RetryDelay(notificationMailRetryBase, notificationMailRetryLimit, max(0, job.attempts-1))
	nextRetry := now.Add(delay)
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if job.daily {
			nextSlot, err := nextDailyRunAt(now, timeZone, dailyHour)
			if err != nil {
				nextSlot = now.Add(24 * time.Hour)
			}
			if !nextRetry.Before(nextSlot) || !nextRetry.Before(job.dailyDueAt.Add(notificationMailInstantMaxAge)) {
				_, err = tx.ExecContext(ctx, `UPDATE member_notification_preferences
					SET email_daily_next_at = $4,
						email_daily_attempts = 0,
						email_daily_lease_token = NULL,
						email_daily_lease_expires_at = NULL
					WHERE (tenant_id, member_id, email_daily_lease_token) = ($1, $2, $3)`,
					job.tenantID, job.memberID, job.token, nextSlot)
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE member_notification_preferences
				SET email_daily_next_at = $4,
					email_daily_lease_token = NULL,
					email_daily_lease_expires_at = NULL
				WHERE (tenant_id, member_id, email_daily_lease_token) = ($1, $2, $3)`,
				job.tenantID, job.memberID, job.token, nextRetry)
			return err
		}
		expiresAt := noticeLatestAt.Add(notificationMailInstantMaxAge)
		if !nextRetry.Before(expiresAt) {
			_, err := tx.ExecContext(ctx, `UPDATE member_notification_mail_deliveries
				SET status = 'failed',
					next_attempt_at = NULL,
					lease_token = NULL,
					lease_expires_at = NULL,
					failure_reason = 'expired'
				WHERE (tenant_id, notification_id, lease_token) = ($1, $2, $3) AND status = 'leased'`,
				job.tenantID, job.notificationID, job.token)
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE member_notification_mail_deliveries
			SET status = 'retrying',
				next_attempt_at = $4,
				lease_token = NULL,
				lease_expires_at = NULL,
				failure_reason = 'smtp_error'
			WHERE (tenant_id, notification_id, lease_token) = ($1, $2, $3) AND status = 'leased'`,
			job.tenantID, job.notificationID, job.token, nextRetry)
		return err
	})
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
	body.WriteString("您好：\r\n\r\n")
	body.WriteString(title)
	body.WriteString("\r\n")
	if item.Content != nil {
		if item.Content.WorkItem != nil && item.Content.WorkItem.DisplayCode != "" {
			code := smtpmail.SanitizeHeaderText(item.Content.WorkItem.DisplayCode)
			if code != "" {
				body.WriteString("工作项编号：")
				body.WriteString(code)
				body.WriteString("\r\n")
			}
		}
		if item.Content.StatusChange != nil {
			prev := item.Content.StatusChange.PreviousStatusName
			if prev == "" {
				prev = item.Content.StatusChange.PreviousStatus
			}
			curr := item.Content.StatusChange.StatusName
			if curr == "" {
				curr = item.Content.StatusChange.Status
			}
			if prev != "" && curr != "" {
				body.WriteString("状态变更：")
				body.WriteString(smtpmail.SanitizeHeaderText(prev))
				body.WriteString(" -> ")
				body.WriteString(smtpmail.SanitizeHeaderText(curr))
				body.WriteString("\r\n")
			}
		}
		if item.Content.Due != nil && item.Content.Due.DueDate != "" {
			body.WriteString("截止日期：")
			body.WriteString(smtpmail.SanitizeHeaderText(item.Content.Due.DueDate))
			body.WriteString("\r\n")
		}
		for _, paragraph := range item.Content.Paragraphs {
			line := sanitizeMailBodyLine(paragraph)
			if line != "" {
				body.WriteString("\r\n")
				body.WriteString(line)
				body.WriteString("\r\n")
			}
		}
		for _, field := range item.Content.Fields {
			label := smtpmail.SanitizeHeaderText(field.Label)
			value := smtpmail.SanitizeHeaderText(field.Value)
			if label != "" {
				body.WriteString(label)
				body.WriteString("：")
				body.WriteString(value)
				body.WriteString("\r\n")
			}
		}
	}
	if link := notificationMailItemURL(workItemTemplate, baseOrigin, item); link != "" {
		body.WriteString("\r\n查看详情：\r\n")
		body.WriteString(link)
		body.WriteString("\r\n")
	}
	appendNotificationMailOptOut(&body, baseOrigin)
	return subject, body.String()
}

func formatDailyNotificationMail(orgName string, items []notificationbiz.MemberNotification, totalCount int, workItemTemplate, baseOrigin string) (string, string) {
	org := smtpmail.SanitizeHeaderText(orgName)
	subject := fmt.Sprintf("每日未读通知汇总（%d 条）", totalCount)
	if org != "" {
		subject = truncateRunes(fmt.Sprintf("[%s] 每日未读通知汇总（%d 条）", org, totalCount), notificationMailMaxSubjectRunes)
	}

	var body strings.Builder
	body.WriteString("您好：\r\n\r\n")
	body.WriteString(fmt.Sprintf("您有 %d 条新的未读通知：\r\n\r\n", totalCount))
	limit := min(len(items), notificationMailDailyDigestMax)
	for i := range limit {
		item := items[i]
		title := smtpmail.SanitizeHeaderText(notificationMailTitle(item))
		if title == "" {
			title = "新的未读通知"
		}
		body.WriteString(fmt.Sprintf("%d. %s", i+1, title))
		if link := notificationMailItemURL(workItemTemplate, baseOrigin, item); link != "" {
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

func sanitizeMailBodyLine(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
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
