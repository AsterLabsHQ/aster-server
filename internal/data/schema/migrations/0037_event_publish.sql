-- aster:phase=contract
-- aster:min-compatible-version=37
-- Project and space readers use the sequence assigned at commit.
ALTER TABLE event_relay_streams RENAME TO event_log_streams;
ALTER TABLE event_relay_queue RENAME TO event_log_positions;
DROP INDEX event_relay_pending_by_availability;
DROP INDEX event_relay_pending_by_stream;
ALTER TABLE event_log_positions
    DROP COLUMN schema_version,
    DROP COLUMN attempt_count,
    DROP COLUMN lease_token,
    DROP COLUMN available_at,
    DROP COLUMN published_at,
    DROP COLUMN blocked_at,
    DROP COLUMN blocked_reason,
    DROP COLUMN trace_parent,
    DROP COLUMN trace_state;
ALTER INDEX event_relay_queue_outbox_position RENAME TO event_log_positions_outbox_position;
ALTER INDEX event_relay_queue_project_type_sequence RENAME TO event_log_positions_project_type_sequence;
ALTER TABLE event_log_streams RENAME CONSTRAINT event_relay_streams_pkey TO event_log_streams_pkey;
ALTER TABLE event_log_streams RENAME CONSTRAINT event_relay_streams_last_sequence_check TO event_log_streams_last_sequence_check;
ALTER TABLE event_log_streams RENAME CONSTRAINT event_relay_streams_scope_kind_check TO event_log_streams_scope_kind_check;
ALTER TABLE event_log_positions RENAME CONSTRAINT event_relay_queue_pkey TO event_log_positions_pkey;
ALTER TABLE event_log_positions RENAME CONSTRAINT event_relay_queue_scope_kind_event_id_key TO event_log_positions_scope_kind_event_id_key;
ALTER TABLE event_log_positions RENAME CONSTRAINT event_relay_queue_stream_sequence_check TO event_log_positions_stream_sequence_check;
ALTER TABLE event_log_positions RENAME CONSTRAINT event_relay_queue_outbox_position_check TO event_log_positions_outbox_position_check;
ALTER TABLE event_log_positions RENAME CONSTRAINT event_relay_queue_tenant_id_scope_kind_scope_id_fkey TO event_log_positions_stream_fkey;

DROP TABLE event_projection_counts;
DROP TABLE event_projection_inbox;
DROP TABLE event_projection_quarantine;

ALTER TABLE event_projection_partition_offsets RENAME TO message_offsets;
ALTER TABLE message_offsets RENAME CONSTRAINT event_projection_partition_offsets_pkey TO message_offsets_pkey;
ALTER TABLE message_offsets RENAME CONSTRAINT event_projection_partition_offsets_cluster_id_check TO message_offsets_cluster_id_check;
ALTER TABLE message_offsets RENAME CONSTRAINT event_projection_partition_offsets_group_id_check TO message_offsets_group_id_check;
ALTER TABLE message_offsets RENAME CONSTRAINT event_projection_partition_offsets_next_offset_check TO message_offsets_next_offset_check;
ALTER TABLE message_offsets RENAME CONSTRAINT event_projection_partition_offsets_partition_check TO message_offsets_partition_check;
ALTER TABLE message_offsets RENAME CONSTRAINT event_projection_partition_offsets_topic_id_check TO message_offsets_topic_id_check;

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

CREATE OR REPLACE VIEW runtime_table_write_policy AS
 SELECT relation_name,
    update_column
   FROM ( VALUES ('account_credential_audit_events'::name,NULL::name), ('agent_audits'::name,NULL::name), ('agent_configs'::name,NULL::name), ('agent_receipts'::name,NULL::name), ('agent_run_activities'::name,NULL::name), ('agent_usage'::name,NULL::name), ('application_management_audit'::name,NULL::name), ('audit_events'::name,NULL::name), ('automation_rule_revisions'::name,NULL::name), ('cross_space_event_authorizations'::name,NULL::name), ('event_outbox'::name,'cross_space_authorizations_captured'::name), ('message_outbox'::name,NULL::name), ('project_config_revisions'::name,NULL::name), ('project_record_flows'::name,NULL::name), ('project_template_lifecycle_audit'::name,NULL::name), ('project_template_revisions'::name,NULL::name), ('record_node_personal_plan_revisions'::name,NULL::name), ('record_plan_revisions'::name,NULL::name), ('record_workflow_migrations'::name,NULL::name), ('space_audit_events'::name,NULL::name), ('space_event_outbox'::name,NULL::name), ('tenant_member_audit_events'::name,NULL::name), ('tenant_organization_directory_events'::name,NULL::name), ('tenant_permission_group_events'::name,NULL::name), ('tenant_planning_team_events'::name,NULL::name), ('tenant_work_calendar_revisions'::name,NULL::name), ('user_account_audit_events'::name,NULL::name)) policy(relation_name, update_column);
