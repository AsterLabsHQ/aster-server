-- aster:phase=expand
-- Personal daily working minutes and absences of a member, owned by planning.
-- Tenants and members belong to identity, so there are no foreign keys.
CREATE TABLE member_work_times (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    daily_minutes integer,
    absences jsonb NOT NULL DEFAULT '[]'::jsonb,
    revision bigint NOT NULL DEFAULT 1,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, member_id),
    CONSTRAINT member_work_times_daily_minutes_check CHECK (daily_minutes IS NULL OR daily_minutes BETWEEN 1 AND 1440),
    CONSTRAINT member_work_times_absences_check CHECK (jsonb_typeof(absences) = 'array' AND jsonb_array_length(absences) <= 200),
    CONSTRAINT member_work_times_revision_check CHECK (revision > 0)
);
