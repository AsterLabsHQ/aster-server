CREATE TABLE event_projection_partition_offsets (
    consumer text COLLATE "C" NOT NULL,
    cluster_id text COLLATE "C" NOT NULL CHECK (cluster_id ~ '^[A-Za-z0-9._-]{1,249}$' AND cluster_id NOT IN ('.', '..')),
    topic_id uuid NOT NULL CHECK (topic_id <> '00000000-0000-0000-0000-000000000000'),
    group_id text COLLATE "C" NOT NULL CHECK (octet_length(group_id) BETWEEN 1 AND 512 AND btrim(group_id) <> ''),
    partition integer NOT NULL CHECK (partition >= 0),
    next_offset bigint NOT NULL CHECK (next_offset >= 0),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (consumer, cluster_id, topic_id, group_id, partition)
);

-- Preserve earlier operator diagnostics in an unbound bucket. New broker
-- deliveries are identified by the immutable topic ID within their cluster.
ALTER TABLE event_projection_quarantine
    ADD COLUMN cluster_id text COLLATE "C" NOT NULL DEFAULT '',
    ADD COLUMN topic_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    ADD CONSTRAINT event_projection_quarantine_topic_scope CHECK (
        (cluster_id = '' AND topic_id = '00000000-0000-0000-0000-000000000000')
        OR (cluster_id ~ '^[A-Za-z0-9._-]{1,249}$' AND cluster_id NOT IN ('.', '..')
            AND topic_id <> '00000000-0000-0000-0000-000000000000')
    ),
    DROP CONSTRAINT event_projection_quarantine_pkey,
    ADD PRIMARY KEY (consumer, stream, cluster_id, topic_id, partition, offset_id);
