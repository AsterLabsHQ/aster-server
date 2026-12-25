-- aster:phase=expand
-- The time every work item spent in each status, for flow metrics (cumulative
-- flow, lead and cycle time). Projects and work items belong to other services,
-- so there are no foreign keys. Queries join records to check visibility.
CREATE TABLE metric_work_item_status_spans (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    seq integer NOT NULL CHECK (seq > 0),
    type_id text NOT NULL CHECK (type_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    status_id text NOT NULL CHECK (status_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    status_category text NOT NULL CHECK (status_category IN ('todo', 'in_progress', 'done')),
    entered_at timestamptz NOT NULL,
    exited_at timestamptz,
    entered_revision bigint NOT NULL CHECK (entered_revision > 0),
    synthetic boolean NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id, project_id, record_id, seq),
    CONSTRAINT metric_work_item_status_spans_record_id_check
        CHECK (uuid_extract_version(record_id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT metric_work_item_status_spans_interval_check
        CHECK (exited_at IS NULL OR exited_at >= entered_at)
);

CREATE UNIQUE INDEX metric_work_item_status_spans_revision_idx
    ON metric_work_item_status_spans (tenant_id, project_id, record_id, entered_revision);
CREATE UNIQUE INDEX metric_work_item_status_spans_open_idx
    ON metric_work_item_status_spans (tenant_id, project_id, record_id)
    WHERE exited_at IS NULL;
CREATE INDEX metric_work_item_status_spans_window_idx
    ON metric_work_item_status_spans (tenant_id, project_id, entered_at, exited_at);

-- How far the spans of a project follow its events. The first pass covers the
-- work items that exist already, in the order of their ids.
CREATE TABLE metric_status_span_progress (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    last_sequence bigint NOT NULL CHECK (last_sequence >= 0),
    backfill_after_record_id uuid,
    backfilled_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id)
);
