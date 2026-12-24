-- aster:phase=expand
-- Changes of many work items that run in the background. The items and their
-- revisions are fixed when the batch is created. The first tried_items of them
-- are done; rejections names those that could not change. Projects and members
-- belong to other services, so there are no foreign keys.
CREATE TABLE record_batches (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    member_id text NOT NULL,
    action text NOT NULL CHECK (action IN ('update', 'transition', 'archive', 'delete')),
    changes jsonb NOT NULL CHECK (jsonb_typeof(changes) = 'object'),
    item_ids uuid[] NOT NULL,
    item_revisions text[] NOT NULL,
    status text NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'completed', 'failed', 'canceled')),
    attempts smallint NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    tried_items integer NOT NULL DEFAULT 0,
    rejections jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(rejections) = 'array'),
    error_code text,
    error_message text,
    created_at timestamptz NOT NULL DEFAULT now(),
    queued_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT record_batches_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_batches_items_check CHECK (cardinality(item_ids) BETWEEN 1 AND 5000
        AND cardinality(item_revisions) = cardinality(item_ids)),
    CONSTRAINT record_batches_progress_check CHECK (tried_items BETWEEN 0 AND cardinality(item_ids)
        AND jsonb_array_length(rejections) <= tried_items
        AND (status <> 'completed' OR tried_items = cardinality(item_ids))),
    CONSTRAINT record_batches_error_check CHECK ((status = 'failed') = (error_code IS NOT NULL)
        AND (error_code IS NULL) = (error_message IS NULL)),
    CONSTRAINT record_batches_finished_check CHECK ((status IN ('queued', 'running')) = (finished_at IS NULL)),
    CONSTRAINT record_batches_expiry_check CHECK (expires_at > created_at)
);
CREATE INDEX record_batches_member_idx ON record_batches (tenant_id, project_id, member_id, created_at DESC, id DESC);
CREATE INDEX record_batches_queue_idx ON record_batches (queued_at, id) WHERE status IN ('queued', 'running');
CREATE INDEX record_batches_expiry_idx ON record_batches (expires_at);
