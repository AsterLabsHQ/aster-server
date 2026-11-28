CREATE TABLE tenant_planning_teams (
    tenant_id text NOT NULL REFERENCES tenants (id),
    id uuid NOT NULL CHECK (id <> '00000000-0000-0000-0000-000000000000'::uuid),
    name text NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    visibility text NOT NULL CHECK (visibility IN ('spaces', 'members')),
    active boolean NOT NULL DEFAULT true,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    cursor_salt uuid NOT NULL DEFAULT gen_random_uuid() CHECK (cursor_salt <> '00000000-0000-0000-0000-000000000000'::uuid),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, id),
    CHECK (updated_at >= created_at)
);

CREATE TABLE tenant_planning_team_members (
    tenant_id text NOT NULL,
    team_id uuid NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, team_id, member_id),
    FOREIGN KEY (tenant_id, team_id) REFERENCES tenant_planning_teams (tenant_id, id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE TABLE tenant_planning_team_departments (
    tenant_id text NOT NULL,
    team_id uuid NOT NULL,
    department_id text NOT NULL,
    PRIMARY KEY (tenant_id, team_id, department_id),
    FOREIGN KEY (tenant_id, team_id) REFERENCES tenant_planning_teams (tenant_id, id),
    FOREIGN KEY (tenant_id, department_id) REFERENCES tenant_departments (tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX tenant_planning_team_departments_by_department
    ON tenant_planning_team_departments (tenant_id, department_id, team_id);

CREATE TABLE tenant_planning_team_spaces (
    tenant_id text NOT NULL,
    team_id uuid NOT NULL,
    space_id text NOT NULL,
    PRIMARY KEY (tenant_id, team_id, space_id),
    FOREIGN KEY (tenant_id, team_id) REFERENCES tenant_planning_teams (tenant_id, id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id)
);

CREATE INDEX tenant_planning_team_spaces_by_space
    ON tenant_planning_team_spaces (tenant_id, space_id, team_id);

-- Planning rosters are consumed only by planning discovery and reports. They
-- do not confer access to projects, spaces, work items, or permission groups.
CREATE VIEW tenant_planning_team_effective_members AS
    SELECT roster.tenant_id, roster.team_id, roster.member_id FROM (
        SELECT tenant_id, team_id, member_id FROM tenant_planning_team_members
        UNION
        SELECT origin.tenant_id, origin.team_id, member.member_id
        FROM tenant_planning_team_departments origin
        JOIN tenant_department_ancestors lineage
            ON (lineage.tenant_id, lineage.ancestor_id) = (origin.tenant_id, origin.department_id)
        JOIN tenant_department_members member
            ON (member.tenant_id, member.department_id) = (lineage.tenant_id, lineage.descendant_id)
    ) roster
    JOIN tenant_members member ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
    WHERE member.disabled_at IS NULL;

CREATE TABLE tenant_planning_team_events (
    tenant_id text NOT NULL,
    team_id uuid NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    after_state jsonb NOT NULL CHECK (jsonb_typeof(after_state) = 'object'
        AND after_state->>'id' IS NOT DISTINCT FROM team_id::text
        AND after_state->'revision' IS NOT DISTINCT FROM to_jsonb(revision)),
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, team_id, revision),
    FOREIGN KEY (tenant_id, team_id) REFERENCES tenant_planning_teams (tenant_id, id),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id),
    CHECK ((revision = 1 AND event_type = 'tenant.planning_team_created')
        OR (revision > 1 AND event_type = 'tenant.planning_team_updated'))
);
