ALTER TABLE space_template_sync_claims DROP CONSTRAINT space_template_sync_claims_kind_check;
ALTER TABLE space_template_sync_claims ADD CONSTRAINT space_template_sync_claims_kind_check
    CHECK (kind IN ('type', 'field', 'role', 'workflow', 'form', 'relation', 'rollup', 'nodeResource', 'taskResource'));
