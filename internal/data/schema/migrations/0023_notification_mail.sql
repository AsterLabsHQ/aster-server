-- aster:phase=expand
-- Per-member notification e-mail preferences, daily digest scheduling, and
-- per-notice instant e-mail delivery state.

ALTER TABLE member_notification_preferences
    ADD COLUMN email_mode text NOT NULL DEFAULT 'off'
        CONSTRAINT member_notification_preferences_email_mode_check
            CHECK (email_mode IN ('off', 'instant', 'daily')),
    ADD COLUMN email_kinds text[] NOT NULL DEFAULT '{}'::text[]
        CONSTRAINT member_notification_preferences_email_kinds_check
            CHECK (cardinality(email_kinds) <= 50),
    ADD COLUMN email_time_zone text NOT NULL DEFAULT 'Asia/Shanghai'
        CONSTRAINT member_notification_preferences_email_time_zone_check
            CHECK (char_length(email_time_zone) BETWEEN 1 AND 128),
    ADD COLUMN email_daily_hour smallint NOT NULL DEFAULT 9
        CONSTRAINT member_notification_preferences_email_daily_hour_check
            CHECK (email_daily_hour BETWEEN 0 AND 23),
    ADD COLUMN email_daily_next_at timestamptz,
    ADD COLUMN email_daily_cursor_at timestamptz,
    ADD COLUMN email_daily_attempts integer NOT NULL DEFAULT 0
        CONSTRAINT member_notification_preferences_email_daily_attempts_check
            CHECK (email_daily_attempts >= 0),
    ADD COLUMN email_daily_lease_token uuid,
    ADD COLUMN email_daily_lease_expires_at timestamptz,
    ADD COLUMN email_daily_last_attempt_at timestamptz,
    ADD COLUMN email_sent_day date,
    ADD COLUMN email_sent_count integer NOT NULL DEFAULT 0
        CONSTRAINT member_notification_preferences_email_sent_count_check
            CHECK (email_sent_count >= 0),
    ADD CONSTRAINT member_notification_preferences_email_daily_lease_check
        CHECK ((email_daily_lease_token IS NULL) = (email_daily_lease_expires_at IS NULL));

CREATE INDEX member_notification_preferences_email_instant_idx
    ON member_notification_preferences (tenant_id, member_id)
    WHERE email_mode = 'instant';

CREATE INDEX member_notification_preferences_email_daily_due_idx
    ON member_notification_preferences (email_daily_next_at, tenant_id, member_id)
    WHERE email_mode = 'daily' AND email_daily_next_at IS NOT NULL;

CREATE INDEX member_notification_preferences_email_daily_leased_idx
    ON member_notification_preferences (tenant_id, member_id, email_daily_lease_expires_at)
    WHERE email_daily_lease_token IS NOT NULL;

CREATE INDEX member_notification_preferences_email_daily_recent_idx
    ON member_notification_preferences (tenant_id, email_daily_last_attempt_at DESC)
    WHERE email_daily_last_attempt_at IS NOT NULL;

CREATE INDEX member_notifications_unread_latest_idx
    ON member_notifications (latest_at DESC, tenant_id, recipient_member_id, id)
    WHERE read_at IS NULL;

CREATE TABLE member_notification_mail_deliveries (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    status text NOT NULL DEFAULT 'leased',
    target_latest_at timestamptz NOT NULL,
    sent_latest_at timestamptz,
    sent_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz,
    lease_token uuid,
    lease_expires_at timestamptz,
    last_attempt_at timestamptz,
    failure_reason text,
    PRIMARY KEY (tenant_id, notification_id),
    FOREIGN KEY (tenant_id, notification_id) REFERENCES member_notifications (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT member_notification_mail_deliveries_status_check CHECK (
        status IN ('leased', 'retrying', 'sent', 'skipped', 'failed')
        AND ((status = 'leased') = (lease_token IS NOT NULL))
        AND ((status = 'leased') = (lease_expires_at IS NOT NULL))
        AND ((status = 'retrying') = (next_attempt_at IS NOT NULL))
    ),
    CONSTRAINT member_notification_mail_deliveries_attempts_check CHECK (attempts >= 0),
    CONSTRAINT member_notification_mail_deliveries_sent_check CHECK ((sent_latest_at IS NULL) = (sent_at IS NULL)),
    CONSTRAINT member_notification_mail_deliveries_reason_check CHECK (failure_reason ~ '^[a-z][a-z0-9_]{0,79}$')
);

CREATE INDEX member_notification_mail_deliveries_retry_idx
    ON member_notification_mail_deliveries (next_attempt_at, tenant_id, notification_id)
    WHERE status = 'retrying';

CREATE INDEX member_notification_mail_deliveries_leased_idx
    ON member_notification_mail_deliveries (tenant_id, recipient_member_id, lease_expires_at)
    WHERE status = 'leased';

CREATE INDEX member_notification_mail_deliveries_tenant_recent_idx
    ON member_notification_mail_deliveries (tenant_id, last_attempt_at DESC)
    WHERE last_attempt_at IS NOT NULL;
