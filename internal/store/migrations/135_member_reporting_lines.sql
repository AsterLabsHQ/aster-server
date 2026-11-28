CREATE TABLE tenant_member_reporting_lines (
    tenant_id text NOT NULL REFERENCES tenant_organization_directories (tenant_id),
    member_id text NOT NULL,
    manager_id text NOT NULL,
    PRIMARY KEY (tenant_id, member_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (tenant_id, manager_id) REFERENCES tenant_members (tenant_id, id),
    CHECK (member_id <> manager_id)
);

CREATE INDEX tenant_member_reporting_lines_by_manager ON tenant_member_reporting_lines (tenant_id, manager_id, member_id);
