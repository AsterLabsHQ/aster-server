-- aster:phase=expand
-- The named color of every status by its ID, empty when none was chosen. The
-- colors stay outside the snapshot, because a new color is not a new workflow
-- version for the work items.
ALTER TABLE project_record_flows ADD COLUMN status_colors jsonb
    CONSTRAINT project_record_flows_status_colors_check CHECK (jsonb_typeof(status_colors) = 'object');
