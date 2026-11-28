ALTER TABLE records
    ADD COLUMN planned_start_date date,
    ADD COLUMN planned_due_date date,
    ADD COLUMN estimate_minutes integer,
    ADD CONSTRAINT records_schedule_valid CHECK (
        (planned_start_date IS NULL OR planned_start_date BETWEEN DATE '0001-01-01' AND DATE '9999-12-31')
        AND (planned_due_date IS NULL OR planned_due_date BETWEEN DATE '0001-01-01' AND DATE '9999-12-31')
        AND (estimate_minutes IS NULL OR estimate_minutes BETWEEN 0 AND 525600)
        AND (planned_start_date IS NULL OR planned_due_date IS NULL OR planned_start_date <= planned_due_date)
    );

CREATE INDEX record_assignees_my_work ON record_assignees (tenant_id, member_id, project_id, record_id);
