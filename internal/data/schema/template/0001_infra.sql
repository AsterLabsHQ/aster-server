-- aster:template-version=1
-- Immutable v1 snapshot. Copy into an independent service's migrations/
-- and apply subsequent changes as new migrations in that service.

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

CREATE TABLE event_outbox (
    "position" bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id text NOT NULL UNIQUE,
    tenant_id text NOT NULL,
    scope_kind text NOT NULL CHECK (scope_kind <> ''),
    scope_id text NOT NULL CHECK (scope_id <> ''),
    event_type text NOT NULL,
    schema_version integer NOT NULL CHECK (schema_version > 0),
    payload jsonb NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX event_outbox_by_scope ON event_outbox (tenant_id, scope_kind, scope_id, "position");

CREATE TABLE event_relay_streams (
    tenant_id text NOT NULL,
    scope_kind text NOT NULL CHECK (scope_kind <> ''),
    scope_id text NOT NULL,
    last_sequence bigint NOT NULL CHECK (last_sequence >= 0),
    PRIMARY KEY (tenant_id, scope_kind, scope_id)
);

CREATE TABLE event_relay_queue (
    tenant_id text NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    stream_sequence bigint NOT NULL CHECK (stream_sequence > 0),
    event_id text NOT NULL,
    event_type text NOT NULL,
    schema_version integer NOT NULL CHECK (schema_version > 0),
    occurred_at timestamptz NOT NULL,
    attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    lease_token uuid,
    available_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    published_at timestamptz,
    blocked_at timestamptz,
    blocked_reason text CHECK (blocked_reason = 'invalid_metadata'),
    outbox_position bigint CHECK (outbox_position > 0),
    trace_parent text,
    trace_state text,
    PRIMARY KEY (tenant_id, scope_kind, scope_id, stream_sequence),
    UNIQUE (scope_kind, event_id),
    FOREIGN KEY (tenant_id, scope_kind, scope_id) REFERENCES event_relay_streams,
    CHECK (lease_token IS NULL OR (published_at IS NULL AND blocked_at IS NULL AND attempt_count > 0)),
    CHECK ((blocked_at IS NULL) = (blocked_reason IS NULL)),
    CHECK (blocked_at IS NULL OR published_at IS NULL)
);

CREATE INDEX event_relay_pending_by_availability ON event_relay_queue
    (available_at, tenant_id, scope_kind, scope_id, stream_sequence)
    WHERE published_at IS NULL AND blocked_at IS NULL;
CREATE INDEX event_relay_pending_by_stream ON event_relay_queue
    (tenant_id, scope_kind, scope_id, stream_sequence) WHERE published_at IS NULL;
CREATE UNIQUE INDEX event_relay_queue_outbox_position ON event_relay_queue
    (scope_kind, outbox_position) WHERE outbox_position IS NOT NULL;
CREATE INDEX event_relay_queue_project_type_sequence ON event_relay_queue
    (tenant_id, scope_id, event_type, stream_sequence) WHERE scope_kind = 'project';

CREATE TABLE event_projection_inbox (
    consumer text NOT NULL COLLATE "C",
    tenant_id text NOT NULL COLLATE "C",
    event_id text NOT NULL COLLATE "C",
    scope_kind text NOT NULL COLLATE "C",
    scope_id text NOT NULL COLLATE "C",
    sequence bigint NOT NULL CHECK (sequence > 0),
    event_type text NOT NULL COLLATE "C",
    schema_version integer NOT NULL CHECK (schema_version > 0),
    occurred_at timestamptz NOT NULL,
    processed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, tenant_id, scope_kind, event_id),
    UNIQUE (consumer, tenant_id, scope_kind, scope_id, sequence)
);

CREATE TABLE event_projection_partition_offsets (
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

CREATE TABLE event_projection_quarantine (
    consumer text NOT NULL COLLATE "C",
    stream text NOT NULL COLLATE "C",
    partition integer NOT NULL CHECK (partition >= 0),
    offset_id bigint NOT NULL CHECK (offset_id >= 0),
    reason text NOT NULL COLLATE "C" CHECK (reason ~ '^[a-z][a-z0-9_]{0,79}$'),
    quarantined_at timestamptz NOT NULL DEFAULT now(),
    cluster_id text NOT NULL COLLATE "C" DEFAULT '',
    topic_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    PRIMARY KEY (consumer, stream, cluster_id, topic_id, partition, offset_id),
    CHECK (stream ~ '^[A-Za-z0-9._-]{1,249}$' AND stream NOT IN ('.', '..')),
    CONSTRAINT event_projection_quarantine_topic_scope CHECK (
        (cluster_id = '' AND topic_id = '00000000-0000-0000-0000-000000000000')
        OR (cluster_id ~ '^[A-Za-z0-9._-]{1,249}$' AND cluster_id NOT IN ('.', '..')
            AND topic_id <> '00000000-0000-0000-0000-000000000000')
    )
);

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
    VALUES ('audit_events'::name, NULL::name), ('event_outbox'::name, NULL::name);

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
