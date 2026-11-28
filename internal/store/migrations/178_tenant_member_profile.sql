ALTER TABLE tenant_members
    ADD COLUMN display_name text,
    ADD COLUMN employee_no text,
    ADD COLUMN job_title text,
    ADD COLUMN employment_type text,
    ADD COLUMN work_email text,
    ADD COLUMN work_phone text,
    ADD COLUMN revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    ADD COLUMN joined_at timestamptz,
    ADD COLUMN left_at timestamptz,
    ADD COLUMN last_login_at timestamptz,
    ADD COLUMN status text GENERATED ALWAYS AS (
        CASE
            WHEN left_at IS NOT NULL THEN 'left'
            WHEN disabled_at IS NOT NULL THEN 'suspended'
            ELSE 'active'
        END
    ) STORED,
    ADD CONSTRAINT tenant_members_profile_text CHECK (
        display_name = btrim(display_name) AND char_length(display_name) BETWEEN 1 AND 120
        AND employee_no = btrim(employee_no) AND char_length(employee_no) BETWEEN 1 AND 80
        AND job_title = btrim(job_title) AND char_length(job_title) BETWEEN 1 AND 120
        AND employment_type = btrim(employment_type) AND char_length(employment_type) BETWEEN 1 AND 80
        AND work_email = btrim(work_email) AND char_length(work_email) BETWEEN 1 AND 254
        AND work_phone = btrim(work_phone) AND char_length(work_phone) BETWEEN 1 AND 40
    ),
    ADD CONSTRAINT tenant_members_departure_order CHECK (
        left_at IS NULL OR (disabled_at IS NOT NULL AND left_at >= disabled_at
            AND (joined_at IS NULL OR left_at >= joined_at))
    );

CREATE UNIQUE INDEX tenant_members_employee_no_unique
    ON tenant_members (tenant_id, employee_no) WHERE employee_no IS NOT NULL;

UPDATE tenant_members member SET last_login_at = login.last_login_at
FROM (
    SELECT tenant_id, member_id, max(created_at) AS last_login_at
    FROM member_sessions GROUP BY tenant_id, member_id
) login
WHERE (member.tenant_id, member.id) = (login.tenant_id, login.member_id);

DROP TRIGGER tenant_members_touch_updated_at ON tenant_members;

CREATE OR REPLACE FUNCTION set_tenant_member_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.joined_at := COALESCE(NEW.joined_at, NEW.created_at);
        NEW.updated_at := COALESCE(NEW.updated_at, GREATEST(NEW.created_at, NEW.disabled_at));
    ELSIF (NEW.display_name, NEW.employee_no, NEW.job_title, NEW.employment_type,
        NEW.work_email, NEW.work_phone, NEW.disabled_at, NEW.left_at)
        IS DISTINCT FROM (OLD.display_name, OLD.employee_no, OLD.job_title, OLD.employment_type,
        OLD.work_email, OLD.work_phone, OLD.disabled_at, OLD.left_at) THEN
        NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, NEW.created_at, NEW.disabled_at, NEW.left_at);
        NEW.revision := OLD.revision + 1;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER tenant_members_touch_updated_at
    BEFORE INSERT OR UPDATE OF display_name, employee_no, job_title, employment_type,
        work_email, work_phone, disabled_at, left_at ON tenant_members
    FOR EACH ROW EXECUTE FUNCTION set_tenant_member_updated_at();

CREATE TABLE tenant_member_audit_events (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    action text NOT NULL CHECK (action IN ('provisioned', 'profile_updated', 'suspended', 'resumed')),
    changed_fields text[] NOT NULL CHECK (
        cardinality(changed_fields) > 0 AND array_position(changed_fields, NULL::text) IS NULL
        AND changed_fields <@ ARRAY['status', 'displayName', 'employeeNo', 'jobTitle', 'employmentType', 'workEmail', 'workPhone']
    ),
    occurred_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, member_id, revision),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE INDEX tenant_member_audit_events_actor
    ON tenant_member_audit_events (tenant_id, actor_member_id, occurred_at);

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
