-- The projection can be rebuilt from retained broker events, including events
-- whose source records no longer exist. It stores only broker envelope metadata.
CREATE TABLE event_projection_inbox (
    consumer text COLLATE "C" NOT NULL,
    tenant_id text COLLATE "C" NOT NULL,
    event_id text COLLATE "C" NOT NULL,
    scope_kind text COLLATE "C" NOT NULL,
    scope_id text COLLATE "C" NOT NULL,
    sequence bigint NOT NULL CHECK (sequence > 0),
    event_type text COLLATE "C" NOT NULL,
    schema_version integer NOT NULL CHECK (schema_version > 0),
    occurred_at timestamptz NOT NULL,
    processed_at timestamptz NOT NULL DEFAULT now(),
    -- Project and space outboxes allocate event IDs independently.
    PRIMARY KEY (consumer, tenant_id, scope_kind, event_id),
    UNIQUE (consumer, tenant_id, scope_kind, scope_id, sequence)
);

CREATE TABLE event_projection_counts (
    consumer text COLLATE "C" NOT NULL,
    tenant_id text COLLATE "C" NOT NULL,
    scope_kind text COLLATE "C" NOT NULL,
    scope_id text COLLATE "C" NOT NULL,
    event_type text COLLATE "C" NOT NULL,
    event_count bigint NOT NULL CHECK (event_count > 0),
    latest_sequence bigint NOT NULL CHECK (latest_sequence > 0),
    PRIMARY KEY (consumer, tenant_id, scope_kind, scope_id, event_type)
);

CREATE TABLE event_projection_quarantine (
    consumer text COLLATE "C" NOT NULL,
    stream text COLLATE "C" NOT NULL CHECK (stream ~ '^[A-Za-z0-9._-]{1,249}$' AND stream NOT IN ('.', '..')),
    partition integer NOT NULL CHECK (partition >= 0),
    offset_id bigint NOT NULL CHECK (offset_id >= 0),
    reason text COLLATE "C" NOT NULL CHECK (reason IN ('invalid_envelope', 'invalid_key', 'identity_conflict')),
    quarantined_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, stream, partition, offset_id)
);
