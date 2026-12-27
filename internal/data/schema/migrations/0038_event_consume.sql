-- aster:phase=expand
-- Stream progress survives expiry of individual inbox entries.
CREATE TABLE event_projection_streams_v2 (
    consumer text NOT NULL,
    tenant_id text NOT NULL,
    stream_kind text NOT NULL CHECK (stream_kind IN ('domain', 'project')),
    stream_key text NOT NULL,
    last_sequence bigint NOT NULL DEFAULT 0 CHECK (last_sequence >= 0),
    PRIMARY KEY (consumer, tenant_id, stream_kind, stream_key)
);
CREATE TABLE event_projection_inbox_v2 (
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
CREATE TABLE event_projection_quarantine_v2 (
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
    CONSTRAINT event_projection_quarantine_v2_partition_fkey FOREIGN KEY (consumer, cluster_id, topic_id, group_id, partition)
        REFERENCES event_projection_partition_offsets (consumer, cluster_id, topic_id, group_id, partition)
);
CREATE INDEX projection_paused_v2 ON event_projection_quarantine_v2 (failed_at) WHERE paused;
