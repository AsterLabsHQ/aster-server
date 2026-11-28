ALTER TABLE record_node_personal_plan_revisions
    DROP CONSTRAINT record_node_personal_plan_revisions_mode_check,
    ADD CONSTRAINT record_node_personal_plan_revisions_mode_check CHECK (mode IN ('node_total', 'per_person', 'dynamic'));
