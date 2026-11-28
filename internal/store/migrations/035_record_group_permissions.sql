ALTER TABLE entity_types
    ADD COLUMN read_group_ids text[] NOT NULL DEFAULT '{}' CHECK (cardinality(read_group_ids) <= 80 AND array_position(read_group_ids, NULL) IS NULL);

ALTER TABLE field_defs
    ADD COLUMN read_group_ids text[] NOT NULL DEFAULT '{}' CHECK (cardinality(read_group_ids) <= 80 AND array_position(read_group_ids, NULL) IS NULL),
    ADD COLUMN write_group_ids text[] NOT NULL DEFAULT '{}' CHECK (cardinality(write_group_ids) <= 80 AND array_position(write_group_ids, NULL) IS NULL);

CREATE INDEX tenant_permission_group_members_member_idx
    ON tenant_permission_group_members (tenant_id, member_id, group_id);
