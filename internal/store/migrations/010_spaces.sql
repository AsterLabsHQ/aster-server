CREATE TABLE spaces (
    tenant_id text NOT NULL REFERENCES tenants (id),
    id text NOT NULL,
    name text NOT NULL,
    PRIMARY KEY (tenant_id, id)
);

CREATE TABLE space_members (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('admin', 'member')),
    PRIMARY KEY (tenant_id, space_id, member_id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE INDEX space_members_by_member ON space_members (tenant_id, member_id, space_id);

ALTER TABLE projects ADD COLUMN space_id text;

INSERT INTO spaces (tenant_id, id, name)
SELECT tenant_id, id, name FROM projects;

INSERT INTO space_members (tenant_id, space_id, member_id, role)
SELECT tenant_id, project_id, member_id, CASE WHEN role = 'admin' THEN 'admin' ELSE 'member' END
FROM project_members;

UPDATE projects SET space_id = id;

ALTER TABLE projects ALTER COLUMN space_id SET NOT NULL;
ALTER TABLE projects ADD CONSTRAINT projects_space_fk
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id);

CREATE INDEX projects_by_space ON projects (tenant_id, space_id, id);
