ALTER TABLE tenant_permission_groups
    ADD COLUMN space_id text,
    ADD CONSTRAINT permission_group_space_fk FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id),
    DROP CONSTRAINT tenant_permission_group_name_unique;

CREATE UNIQUE INDEX tenant_permission_group_name_unique
    ON tenant_permission_groups (tenant_id, name) WHERE space_id IS NULL;

CREATE UNIQUE INDEX space_permission_group_name_unique
    ON tenant_permission_groups (tenant_id, space_id, name) WHERE space_id IS NOT NULL;
