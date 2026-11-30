ALTER TABLE space_template_sync_claims
    DROP CONSTRAINT space_template_sync_claims_kind_check,
    ADD CONSTRAINT space_template_sync_claims_kind_check CHECK (
        kind IN ('type', 'field', 'role', 'workflow', 'form', 'relation', 'rollup', 'aggregateField', 'nodeResource', 'taskResource')
    );

ALTER TABLE record_plan_generated_deliverables
    ADD COLUMN conclusion_node_id text NOT NULL DEFAULT '',
    ADD COLUMN conclusion_workflow_id text NOT NULL DEFAULT '',
    ADD COLUMN conclusion_flow_config_revision bigint NOT NULL DEFAULT 0,
    ADD COLUMN conclusion_workflow_epoch bigint NOT NULL DEFAULT 0,
    ADD CONSTRAINT record_plan_generated_deliverables_conclusion_pin_check CHECK (
        (conclusion_node_id = '' AND conclusion_workflow_id = ''
            AND conclusion_flow_config_revision = 0 AND conclusion_workflow_epoch = 0)
        OR (conclusion_node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND conclusion_workflow_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND conclusion_flow_config_revision > 0 AND conclusion_workflow_epoch >= 0)
    );
