CREATE TABLE space_business_line_node_grant_revisions (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    business_line_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, space_id, business_line_id),
    FOREIGN KEY (tenant_id, space_id, business_line_id)
        REFERENCES space_business_lines (tenant_id, space_id, id)
);

CREATE TABLE space_business_line_node_grants (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    business_line_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('admin', 'super_admin')),
    include_descendants boolean NOT NULL,
    PRIMARY KEY (tenant_id, space_id, business_line_id, member_id),
    FOREIGN KEY (tenant_id, space_id, business_line_id)
        REFERENCES space_business_line_node_grant_revisions (tenant_id, space_id, business_line_id),
    FOREIGN KEY (tenant_id, member_id)
        REFERENCES tenant_members (tenant_id, id)
);
