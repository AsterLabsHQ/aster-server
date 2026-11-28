ALTER TABLE entity_types
    ADD COLUMN work_time_tracking text NOT NULL DEFAULT ''
        CHECK (work_time_tracking IN ('', 'disabled', 'work_item', 'node', 'all'));
