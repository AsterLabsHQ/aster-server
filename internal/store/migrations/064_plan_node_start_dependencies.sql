ALTER TABLE record_plan_activity_dependencies
    DROP CONSTRAINT record_plan_activity_dependencies_check4,
    ADD CONSTRAINT record_plan_activity_dependencies_kind_check
        CHECK (kind = 'finish_to_finish' OR (kind = 'finish_to_start'
            AND (target_node_id <> '' OR target_record_id <> predecessor_record_id)));
