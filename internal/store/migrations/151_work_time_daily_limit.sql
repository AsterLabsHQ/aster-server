ALTER TABLE tenant_work_calendar_revisions
    ADD CONSTRAINT tenant_work_calendar_daily_work_time_limit_minutes_check CHECK (
        CASE
            WHEN NOT (settings ? 'dailyWorkTimeLimitMinutes') THEN true
            WHEN jsonb_typeof(settings->'dailyWorkTimeLimitMinutes') = 'number'
                AND (settings->>'dailyWorkTimeLimitMinutes') COLLATE "C" ~ '^[1-9][0-9]{0,3}$'
                THEN (settings->>'dailyWorkTimeLimitMinutes')::integer BETWEEN 1 AND 1440
            ELSE false
        END
    );
