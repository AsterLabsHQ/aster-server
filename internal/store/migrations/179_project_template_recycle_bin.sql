ALTER TABLE project_templates
    ADD COLUMN lifecycle_revision bigint NOT NULL DEFAULT 1 CHECK (lifecycle_revision > 0),
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN deleted_by_member_id text,
    ADD CONSTRAINT project_template_tombstone_complete CHECK ((deleted_at IS NULL) = (deleted_by_member_id IS NULL)),
    ADD CONSTRAINT project_template_deleted_by_member_fkey FOREIGN KEY (tenant_id, deleted_by_member_id)
        REFERENCES tenant_members (tenant_id, id);

CREATE INDEX project_templates_recycle_bin
    ON project_templates (tenant_id, deleted_at DESC, id DESC) WHERE deleted_at IS NOT NULL;

CREATE TABLE project_template_lifecycle_audit (
    tenant_id text NOT NULL,
    template_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 1),
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    action text NOT NULL CHECK (action IN ('deleted', 'restored')),
    occurred_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, template_id, revision),
    FOREIGN KEY (tenant_id, template_id) REFERENCES project_templates (tenant_id, id),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE INDEX project_template_lifecycle_audit_actor
    ON project_template_lifecycle_audit (tenant_id, actor_member_id, occurred_at);

CREATE OR REPLACE VIEW runtime_table_write_policy AS
SELECT relation_name, update_column
FROM (VALUES
    ('application_management_audit'::name, NULL::name),
    ('audit_events', NULL),
    ('automation_rule_revisions', NULL),
    ('event_outbox', 'cross_space_authorizations_captured'),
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
