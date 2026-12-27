-- aster:phase=expand
-- Messages in their published form. Each destination of an event has its own row.
CREATE TABLE event_outbox_v2 (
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
    CONSTRAINT event_outbox_v2_stream_event_key UNIQUE (tenant_id, source, destination, partition_key, event_id)
);
CREATE TABLE event_relay_streams_v2 (
    tenant_id text NOT NULL,
    source text NOT NULL,
    destination text NOT NULL,
    partition_key text NOT NULL,
    last_sequence bigint NOT NULL CHECK (last_sequence >= 0),
    PRIMARY KEY (tenant_id, source, destination, partition_key)
);
CREATE TABLE event_relay_queue_v2 (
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
    CONSTRAINT event_relay_queue_v2_event_key UNIQUE (tenant_id, source, destination, event_id),
    CONSTRAINT event_relay_queue_v2_stream_fkey FOREIGN KEY (tenant_id, source, destination, partition_key)
        REFERENCES event_relay_streams_v2 (tenant_id, source, destination, partition_key),
    CONSTRAINT event_relay_queue_v2_outbox_fkey FOREIGN KEY (tenant_id, source, destination, partition_key, event_id)
        REFERENCES event_outbox_v2 (tenant_id, source, destination, partition_key, event_id),
    CONSTRAINT event_relay_queue_v2_blocked_check CHECK ((blocked_at IS NULL) = (blocked_reason IS NULL)),
    CONSTRAINT event_relay_queue_v2_settled_check CHECK (published_at IS NULL OR blocked_at IS NULL),
    CONSTRAINT event_relay_queue_v2_lease_check CHECK (lease_token IS NULL
        OR (published_at IS NULL AND blocked_at IS NULL AND attempt_count > 0))
);
CREATE INDEX event_relay_queue_v2_due ON event_relay_queue_v2 (available_at)
    WHERE published_at IS NULL AND blocked_at IS NULL;
CREATE INDEX event_relay_queue_v2_head ON event_relay_queue_v2
    (tenant_id, source, destination, partition_key, stream_sequence) WHERE published_at IS NULL;

-- The outbox is append-only: event_outbox_v2 joins the present list.
CREATE OR REPLACE VIEW runtime_table_write_policy AS
 SELECT relation_name,
    update_column
   FROM ( VALUES ('account_credential_audit_events'::name,NULL::name), ('agent_audits'::name,NULL::name), ('agent_configs'::name,NULL::name), ('agent_receipts'::name,NULL::name), ('agent_run_activities'::name,NULL::name), ('agent_usage'::name,NULL::name), ('application_management_audit'::name,NULL::name), ('audit_events'::name,NULL::name), ('automation_rule_revisions'::name,NULL::name), ('cross_space_event_authorizations'::name,NULL::name), ('event_outbox'::name,'cross_space_authorizations_captured'::name), ('event_outbox_v2'::name,NULL::name), ('project_config_revisions'::name,NULL::name), ('project_record_flows'::name,NULL::name), ('project_template_lifecycle_audit'::name,NULL::name), ('project_template_revisions'::name,NULL::name), ('record_node_personal_plan_revisions'::name,NULL::name), ('record_plan_revisions'::name,NULL::name), ('record_workflow_migrations'::name,NULL::name), ('space_audit_events'::name,NULL::name), ('space_event_outbox'::name,NULL::name), ('tenant_member_audit_events'::name,NULL::name), ('tenant_organization_directory_events'::name,NULL::name), ('tenant_permission_group_events'::name,NULL::name), ('tenant_planning_team_events'::name,NULL::name), ('tenant_work_calendar_revisions'::name,NULL::name), ('user_account_audit_events'::name,NULL::name)) policy(relation_name, update_column);
