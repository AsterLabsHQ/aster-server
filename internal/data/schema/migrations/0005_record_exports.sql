-- aster:phase=expand
-- Work item exports that run in the background. The file is in the object
-- store. record_ids, checked_fields and hidden_fields keep what its owner could
-- read when it was written, for the check before a download. Projects and
-- members belong to other services, so there are no foreign keys; both only end
-- logically.
CREATE TABLE record_exports (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    member_id text NOT NULL,
    request jsonb NOT NULL CHECK (jsonb_typeof(request) = 'object'),
    format text NOT NULL CHECK (format IN ('csv', 'xlsx')),
    status text NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'ready', 'failed', 'canceled')),
    attempts smallint NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    exported_rows integer NOT NULL DEFAULT 0 CHECK (exported_rows >= 0),
    total_rows integer CHECK (total_rows >= 0),
    error_code text,
    error_message text,
    object_key text,
    size_bytes bigint CHECK (size_bytes > 0),
    sha256 bytea CHECK (octet_length(sha256) = 32),
    record_ids uuid[],
    checked_fields text[],
    hidden_fields text[],
    created_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    expires_at timestamptz NOT NULL,
    cleanup_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT record_exports_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_exports_result_check CHECK (CASE WHEN status = 'ready'
        THEN num_nonnulls(object_key, size_bytes, sha256, record_ids, checked_fields, hidden_fields) = 6
            AND cardinality(record_ids) = cardinality(hidden_fields)
        ELSE num_nonnulls(object_key, size_bytes, sha256, record_ids, checked_fields, hidden_fields) = 0 END),
    CONSTRAINT record_exports_error_check CHECK ((status = 'failed') = (error_code IS NOT NULL)
        AND (error_code IS NULL) = (error_message IS NULL)),
    CONSTRAINT record_exports_finished_check CHECK ((status IN ('queued', 'running')) = (finished_at IS NULL)),
    CONSTRAINT record_exports_expiry_check CHECK (expires_at > created_at AND cleanup_at <= expires_at)
);
CREATE INDEX record_exports_member_idx ON record_exports (tenant_id, project_id, member_id, created_at DESC, id DESC);
CREATE INDEX record_exports_queue_idx ON record_exports (created_at, id) WHERE status IN ('queued', 'running');
CREATE INDEX record_exports_cleanup_idx ON record_exports (cleanup_at);
