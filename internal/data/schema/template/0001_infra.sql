-- aster:template-version=1
-- Infrastructure shared by independent service databases.

CREATE FUNCTION set_core_entity_updated_at() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, NEW.created_at);
    RETURN NEW;
END;
$$;
REVOKE EXECUTE ON FUNCTION set_core_entity_updated_at() FROM PUBLIC;

CREATE TABLE audit_events (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    scope_kind text NOT NULL CHECK (scope_kind <> ''),
    scope_id text NOT NULL CHECK (scope_id <> ''),
    actor_kind text NOT NULL CHECK (actor_kind COLLATE "C" ~ '^[a-z][a-z0-9_]{0,79}$'),
    actor_id text CHECK (actor_id <> ''),
    origin_kind text CHECK (origin_kind COLLATE "C" ~ '^[a-z][a-z0-9_]{0,79}$'),
    origin_id text CHECK (origin_id <> ''),
    caused_by_automation_project_id text CHECK (caused_by_automation_project_id <> ''),
    caused_by_automation_run_id text CHECK (caused_by_automation_run_id <> ''),
    request_id text NOT NULL,
    event_type text NOT NULL,
    resource_type text NOT NULL,
    resource_id text NOT NULL,
    resource_revision bigint CHECK (resource_revision > 0),
    details jsonb NOT NULL,
    private_changes jsonb CHECK (private_changes IS NULL OR jsonb_typeof(private_changes) = 'array'),
    occurred_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, scope_kind, scope_id, id),
    CHECK ((origin_kind IS NULL) = (origin_id IS NULL)),
    CONSTRAINT audit_events_automation_causation_pair CHECK (
        (caused_by_automation_project_id IS NULL) = (caused_by_automation_run_id IS NULL)
    )
);

CREATE INDEX audit_events_by_resource ON audit_events
    (tenant_id, scope_kind, scope_id, resource_type, resource_id, occurred_at);
CREATE INDEX audit_events_automation_causation_run ON audit_events
    (tenant_id, caused_by_automation_project_id, caused_by_automation_run_id)
    WHERE caused_by_automation_run_id IS NOT NULL;

-- Messages in their published form. Each destination of an event has its own row.
CREATE TABLE message_outbox (
    tenant_id text NOT NULL,
    source text NOT NULL,
    event_id uuid NOT NULL,
    destination text NOT NULL,
    partition_key text NOT NULL,
    project_id text,
    headers jsonb NOT NULL CHECK (jsonb_typeof(headers) = 'object'),
    payload bytea NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, source, destination, event_id),
    CONSTRAINT message_outbox_stream_event_key UNIQUE (tenant_id, source, destination, partition_key, event_id)
);
CREATE TABLE message_relay_streams (
    tenant_id text NOT NULL,
    source text NOT NULL,
    destination text NOT NULL,
    partition_key text NOT NULL,
    last_sequence bigint NOT NULL CHECK (last_sequence >= 0),
    PRIMARY KEY (tenant_id, source, destination, partition_key)
);
CREATE TABLE message_relay_queue (
    tenant_id text NOT NULL,
    source text NOT NULL,
    destination text NOT NULL,
    partition_key text NOT NULL,
    stream_sequence bigint NOT NULL CHECK (stream_sequence > 0),
    event_id uuid NOT NULL,
    attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    trace_parent text,
    trace_state text,
    available_at timestamptz NOT NULL DEFAULT now(),
    lease_token uuid,
    published_at timestamptz,
    blocked_at timestamptz,
    blocked_reason text CHECK (blocked_reason IN ('invalid_metadata', 'invalid_headers', 'invalid_key', 'invalid_payload')),
    PRIMARY KEY (tenant_id, source, destination, partition_key, stream_sequence),
    CONSTRAINT message_relay_queue_event_key UNIQUE (tenant_id, source, destination, event_id),
    CONSTRAINT message_relay_queue_stream_fkey FOREIGN KEY (tenant_id, source, destination, partition_key)
        REFERENCES message_relay_streams (tenant_id, source, destination, partition_key),
    CONSTRAINT message_relay_queue_outbox_fkey FOREIGN KEY (tenant_id, source, destination, partition_key, event_id)
        REFERENCES message_outbox (tenant_id, source, destination, partition_key, event_id),
    CONSTRAINT message_relay_queue_blocked_check CHECK ((blocked_at IS NULL) = (blocked_reason IS NULL)),
    CONSTRAINT message_relay_queue_settled_check CHECK (published_at IS NULL OR blocked_at IS NULL),
    CONSTRAINT message_relay_queue_lease_check CHECK (lease_token IS NULL
        OR (published_at IS NULL AND blocked_at IS NULL AND attempt_count > 0))
);
CREATE INDEX message_relay_queue_due ON message_relay_queue (available_at)
    WHERE published_at IS NULL AND blocked_at IS NULL;
CREATE INDEX message_relay_queue_head ON message_relay_queue
    (tenant_id, source, destination, partition_key, stream_sequence) WHERE published_at IS NULL;

CREATE TABLE message_offsets (
    consumer text NOT NULL COLLATE "C",
    cluster_id text NOT NULL COLLATE "C",
    topic_id uuid NOT NULL CHECK (topic_id <> '00000000-0000-0000-0000-000000000000'),
    group_id text NOT NULL COLLATE "C",
    partition integer NOT NULL CHECK (partition >= 0),
    next_offset bigint NOT NULL CHECK (next_offset >= 0),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (consumer, cluster_id, topic_id, group_id, partition),
    CHECK (cluster_id ~ '^[A-Za-z0-9._-]{1,249}$' AND cluster_id NOT IN ('.', '..')),
    CHECK (octet_length(group_id) >= 1 AND octet_length(group_id) <= 512 AND btrim(group_id) <> '')
);

-- Stream progress survives expiry of individual inbox entries.
CREATE TABLE message_inbox_streams (
    consumer text NOT NULL,
    tenant_id text NOT NULL,
    stream_kind text NOT NULL CHECK (stream_kind IN ('domain', 'project')),
    stream_key text NOT NULL,
    last_sequence bigint NOT NULL DEFAULT 0 CHECK (last_sequence >= 0),
    PRIMARY KEY (consumer, tenant_id, stream_kind, stream_key)
);
CREATE TABLE message_inbox (
    consumer text NOT NULL,
    tenant_id text NOT NULL,
    source text NOT NULL,
    event_id uuid NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    source_sequence bigint NOT NULL CHECK (source_sequence > 0),
    project_id text,
    project_seq bigint CHECK (project_seq > 0),
    processed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, tenant_id, source, event_id),
    CHECK ((project_id IS NULL) = (project_seq IS NULL)),
    UNIQUE (consumer, tenant_id, project_id, project_seq)
);
CREATE TABLE message_quarantine (
    consumer text NOT NULL COLLATE pg_catalog."C",
    cluster_id text NOT NULL COLLATE pg_catalog."C",
    topic_id uuid NOT NULL,
    group_id text NOT NULL COLLATE pg_catalog."C",
    topic text NOT NULL,
    partition integer NOT NULL CHECK (partition >= 0),
    offset_id bigint NOT NULL CHECK (offset_id >= 0),
    reason text NOT NULL CHECK (reason <> ''),
    failures integer NOT NULL CHECK (failures > 0),
    raw_key bytea,
    raw_headers bytea NOT NULL,
    raw_value bytea,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    failed_at timestamptz NOT NULL DEFAULT now(),
    paused boolean NOT NULL DEFAULT false,
    released_at timestamptz,
    CHECK (NOT paused OR released_at IS NULL),
    PRIMARY KEY (consumer, cluster_id, topic_id, group_id, partition, offset_id),
    CONSTRAINT message_quarantine_partition_fkey FOREIGN KEY (consumer, cluster_id, topic_id, group_id, partition)
        REFERENCES message_offsets (consumer, cluster_id, topic_id, group_id, partition)
);
CREATE INDEX message_quarantine_paused ON message_quarantine (failed_at) WHERE paused;

CREATE TABLE background_job_leases (
    queue_kind text NOT NULL CHECK (queue_kind <> ''),
    tenant_id text NOT NULL,
    scope_id text NOT NULL,
    job_key text NOT NULL CHECK (job_key <> ''),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    blocked_at timestamptz,
    lease_token uuid,
    leased_until timestamptz,
    failure_code text CHECK (failure_code ~ '^[a-z0-9_]{1,80}$'),
    PRIMARY KEY (queue_kind, tenant_id, scope_id, job_key),
    CHECK ((lease_token IS NULL) = (leased_until IS NULL)),
    CHECK (blocked_at IS NULL OR (lease_token IS NULL AND attempts > 0))
);

CREATE INDEX background_job_leases_tenant ON background_job_leases (tenant_id);
CREATE INDEX background_job_leases_expiry ON background_job_leases (leased_until)
    WHERE leased_until IS NOT NULL;

CREATE TABLE job_delivery_scopes (
    queue_kind text NOT NULL CHECK (queue_kind <> ''),
    tenant_id text NOT NULL,
    route_key text NOT NULL,
    last_claimed_at timestamptz NOT NULL DEFAULT '-infinity',
    consecutive_timeouts integer NOT NULL DEFAULT 0 CHECK (consecutive_timeouts BETWEEN 0 AND 3),
    blocked_until timestamptz,
    PRIMARY KEY (queue_kind, tenant_id, route_key),
    CHECK (route_key <> '' OR (consecutive_timeouts = 0 AND blocked_until IS NULL))
);

CREATE INDEX job_delivery_scopes_tenant ON job_delivery_scopes (tenant_id);

CREATE TABLE idempotency_keys (
    tenant_id text NOT NULL,
    scope_kind text NOT NULL CHECK (scope_kind <> ''),
    scope_id text NOT NULL CHECK (scope_id <> ''),
    actor_kind text NOT NULL CHECK (actor_kind <> ''),
    actor_id text NOT NULL CHECK (actor_id <> ''),
    operation text NOT NULL,
    key text NOT NULL CHECK (length(key) BETWEEN 1 AND 128),
    request_hash bytea NOT NULL,
    response jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz,
    PRIMARY KEY (tenant_id, scope_kind, scope_id, actor_kind, actor_id, operation, key)
);

-- Terminal receipts and tombstones have no expiry.
CREATE INDEX idempotency_keys_expiry ON idempotency_keys (expires_at)
    WHERE expires_at IS NOT NULL;

CREATE VIEW runtime_table_write_policy (relation_name, update_column) AS
    VALUES ('audit_events'::name, NULL::name), ('message_outbox'::name, NULL::name);

CREATE TABLE runtime_active_grants (
    role_name text NOT NULL,
    object_name text NOT NULL,
    owner_service text NOT NULL,
    permissions text NOT NULL CHECK (permissions <> ''),
    task text NOT NULL,
    role_grants_checksum text NOT NULL CHECK (role_grants_checksum <> ''),
    lock_column text,
    grants_version bigint NOT NULL CHECK (grants_version > 0),
    min_compatible_grants_version bigint NOT NULL CHECK (
        min_compatible_grants_version BETWEEN 0 AND grants_version
    ),
    PRIMARY KEY (role_name, object_name),
    CHECK (object_name NOT IN ('schema_migrations', 'runtime_active_grants'))
);
REVOKE ALL ON runtime_active_grants FROM PUBLIC;
