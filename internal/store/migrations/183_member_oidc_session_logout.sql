ALTER TABLE member_sessions
    ADD COLUMN provider_client_id text,
    ADD COLUMN provider_session_scope bytea,
    ADD CONSTRAINT member_sessions_provider_scope_complete CHECK (
        (provider_client_id IS NULL AND provider_session_scope IS NULL)
        OR (provider_client_id IS NOT NULL AND provider_session_scope IS NOT NULL
            AND octet_length(provider_client_id) BETWEEN 1 AND 512
            AND octet_length(provider_session_scope) = 32)
    );

CREATE INDEX member_sessions_active_provider_scope
    ON member_sessions (provider_session_scope) WHERE revoked_at IS NULL AND provider_session_scope IS NOT NULL;

CREATE TABLE member_oidc_session_revocations (
    provider_session_scope bytea NOT NULL CHECK (octet_length(provider_session_scope) = 32),
    subject text NOT NULL CHECK (octet_length(subject) <= 255),
    revoked_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (provider_session_scope, subject)
);

CREATE OR REPLACE VIEW runtime_table_write_policy AS
SELECT relation_name, update_column
FROM (VALUES
    ('application_management_audit'::name, NULL::name),
    ('audit_events', NULL),
    ('automation_rule_revisions', NULL),
    ('event_outbox', 'cross_space_authorizations_captured'),
    ('member_oidc_session_revocations', NULL),
    ('project_config_revisions', NULL),
    ('project_definition_releases', NULL),
    ('project_record_flows', NULL),
    ('project_template_lifecycle_audit', NULL),
    ('project_template_revisions', NULL),
    ('space_config_audit_events', NULL),
    ('space_config_outbox', NULL),
    ('space_config_releases', NULL),
    ('tenant_member_audit_events', NULL),
    ('tenant_organization_directory_events', NULL),
    ('tenant_permission_group_events', NULL),
    ('tenant_planning_team_events', NULL),
    ('tenant_work_calendar_revisions', NULL)
) AS policy(relation_name, update_column);
