CREATE INDEX work_time_entries_active_member_date
    ON work_time_entries (tenant_id, member_id, work_date DESC, id DESC)
    WHERE voided_at IS NULL;

ALTER TABLE tenant_work_calendar_revisions
    ADD CONSTRAINT tenant_work_calendar_standard_daily_minutes_check CHECK (
        CASE
            WHEN NOT (settings ? 'standardDailyMinutes') THEN true
            WHEN jsonb_typeof(settings->'standardDailyMinutes') = 'number'
                AND (settings->>'standardDailyMinutes') COLLATE "C" ~ '^[1-9][0-9]{0,3}$'
                THEN (settings->>'standardDailyMinutes')::integer BETWEEN 1 AND 1440
            ELSE false
        END
    );
