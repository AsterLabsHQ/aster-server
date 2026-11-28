CREATE TABLE space_department_grant_revisions (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, space_id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id)
);

CREATE TABLE space_department_grants (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    department_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('admin', 'member')),
    PRIMARY KEY (tenant_id, space_id, department_id, role),
    FOREIGN KEY (tenant_id, space_id) REFERENCES space_department_grant_revisions (tenant_id, space_id),
    FOREIGN KEY (tenant_id, department_id) REFERENCES tenant_departments (tenant_id, id)
);

CREATE INDEX space_department_grants_by_department ON space_department_grants (tenant_id, department_id, space_id);

CREATE VIEW space_effective_members AS
    SELECT membership.tenant_id, membership.space_id, membership.member_id,
        CASE WHEN bool_or(membership.role = 'admin') THEN 'admin' ELSE 'member' END AS role
    FROM (
        SELECT tenant_id, space_id, member_id, role FROM space_members
        UNION ALL
        SELECT grant_rule.tenant_id, grant_rule.space_id, department_member.member_id, grant_rule.role
        FROM space_department_grants grant_rule
        JOIN tenant_department_ancestors lineage
            ON (lineage.tenant_id, lineage.ancestor_id) = (grant_rule.tenant_id, grant_rule.department_id)
        JOIN tenant_department_members department_member
            ON (department_member.tenant_id, department_member.department_id) = (lineage.tenant_id, lineage.descendant_id)
    ) membership
    JOIN tenant_members member
        ON (member.tenant_id, member.id) = (membership.tenant_id, membership.member_id)
    WHERE member.disabled_at IS NULL
    GROUP BY membership.tenant_id, membership.space_id, membership.member_id;

CREATE OR REPLACE FUNCTION permission_group_space_allows(scope_tenant text, group_space text,
    scope_project text, scope_space text, viewer text)
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT group_space IS NULL OR EXISTS (
        SELECT 1 FROM space_effective_members m
        WHERE (m.tenant_id, m.space_id, m.member_id) = (scope_tenant, group_space, NULLIF(viewer, ''))
            AND ((scope_project IS NULL AND scope_space = group_space)
                OR (scope_space IS NULL AND EXISTS (
                    SELECT 1 FROM projects p
                    WHERE (p.tenant_id, p.id, p.space_id) = (scope_tenant, scope_project, group_space)
                )))
    )
$$;
