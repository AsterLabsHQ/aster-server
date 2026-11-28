CREATE TABLE event_relay_streams (
    tenant_id text NOT NULL,
    scope_kind text NOT NULL CHECK (scope_kind IN ('project', 'space')),
    scope_id text NOT NULL,
    last_sequence bigint NOT NULL CHECK (last_sequence > 0),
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
    PRIMARY KEY (tenant_id, scope_kind, scope_id, stream_sequence),
    UNIQUE (scope_kind, event_id),
    FOREIGN KEY (tenant_id, scope_kind, scope_id) REFERENCES event_relay_streams (tenant_id, scope_kind, scope_id),
    CHECK (lease_token IS NULL OR (published_at IS NULL AND blocked_at IS NULL AND attempt_count > 0)),
    CHECK ((blocked_at IS NULL) = (blocked_reason IS NULL)),
    CHECK (blocked_at IS NULL OR published_at IS NULL)
);

CREATE INDEX event_relay_pending_by_stream ON event_relay_queue
    (tenant_id, scope_kind, scope_id, stream_sequence) WHERE published_at IS NULL;
CREATE INDEX event_relay_pending_by_availability ON event_relay_queue
    (available_at, tenant_id, scope_kind, scope_id, stream_sequence) WHERE published_at IS NULL AND blocked_at IS NULL;

CREATE FUNCTION enqueue_event_relay() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    relay_scope_kind text := TG_ARGV[0];
    relay_scope_id text;
BEGIN
    IF relay_scope_kind = 'project' THEN
        relay_scope_id := NEW.project_id;
    ELSE
        relay_scope_id := NEW.space_id;
    END IF;

    -- A scope row is locked through the producer commit, so a later sequence
    -- cannot become visible first. Rollbacks also roll back the allocation.
    WITH allocated AS (
        INSERT INTO event_relay_streams AS stream (tenant_id, scope_kind, scope_id, last_sequence)
        VALUES (NEW.tenant_id, relay_scope_kind, relay_scope_id, 1)
        ON CONFLICT (tenant_id, scope_kind, scope_id) DO UPDATE
        SET last_sequence = stream.last_sequence + 1
        RETURNING last_sequence
    )
    INSERT INTO event_relay_queue (tenant_id, scope_kind, scope_id, stream_sequence,
        event_id, event_type, schema_version, occurred_at)
    SELECT NEW.tenant_id, relay_scope_kind, relay_scope_id, last_sequence,
        NEW.event_id, NEW.event_type, NEW.schema_version, NEW.occurred_at
    FROM allocated;

    RETURN NEW;
END;
$$;

CREATE TRIGGER relay_event_outbox_insert AFTER INSERT ON event_outbox
    FOR EACH ROW EXECUTE FUNCTION enqueue_event_relay('project');
CREATE TRIGGER relay_space_config_outbox_insert AFTER INSERT ON space_config_outbox
    FOR EACH ROW EXECUTE FUNCTION enqueue_event_relay('space');
