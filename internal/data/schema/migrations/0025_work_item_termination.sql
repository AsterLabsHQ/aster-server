-- aster:phase=expand
-- Add termination and freeze state columns on records, extend header/lifecycle
-- triggers, allow follower notifications for the new lifecycle events, and skip
-- terminated/frozen targets when enqueueing cross-project node starts.

ALTER TABLE records
    ADD COLUMN terminated_at timestamp with time zone,
    ADD COLUMN terminated_by_member_id text,
    ADD COLUMN termination_reason_id text,
    ADD COLUMN termination_note text,
    ADD COLUMN frozen_at timestamp with time zone,
    ADD COLUMN frozen_by_member_id text,
    ADD COLUMN freeze_note text;

ALTER TABLE records
    ADD CONSTRAINT records_termination_requires_time CHECK (
        terminated_at IS NOT NULL OR (terminated_by_member_id IS NULL AND termination_reason_id IS NULL AND termination_note IS NULL)
    ) NOT VALID,
    ADD CONSTRAINT records_termination_reason_id_check CHECK (
        termination_reason_id IS NULL OR (termination_reason_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'
    ) NOT VALID,
    ADD CONSTRAINT records_termination_note_length CHECK (
        termination_note IS NULL OR length(termination_note) <= 1000
    ) NOT VALID,
    ADD CONSTRAINT records_freeze_requires_time CHECK (
        frozen_at IS NOT NULL OR (frozen_by_member_id IS NULL AND freeze_note IS NULL)
    ) NOT VALID,
    ADD CONSTRAINT records_freeze_note_length CHECK (
        freeze_note IS NULL OR length(freeze_note) <= 1000
    ) NOT VALID,
    ADD CONSTRAINT records_terminated_by_member_fk FOREIGN KEY (tenant_id, terminated_by_member_id)
        REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (terminated_by_member_id) NOT VALID,
    ADD CONSTRAINT records_frozen_by_member_fk FOREIGN KEY (tenant_id, frozen_by_member_id)
        REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (frozen_by_member_id) NOT VALID;

ALTER TABLE records
    VALIDATE CONSTRAINT records_termination_requires_time,
    VALIDATE CONSTRAINT records_termination_reason_id_check,
    VALIDATE CONSTRAINT records_termination_note_length,
    VALIDATE CONSTRAINT records_freeze_requires_time,
    VALIDATE CONSTRAINT records_freeze_note_length,
    VALIDATE CONSTRAINT records_terminated_by_member_fk,
    VALIDATE CONSTRAINT records_frozen_by_member_fk;

CREATE OR REPLACE TRIGGER records_advance_node_lifecycle_stamp
    BEFORE UPDATE OF archived_at, deleted_at, terminated_at, frozen_at ON records
    FOR EACH ROW WHEN (
        OLD.archived_at IS DISTINCT FROM NEW.archived_at
        OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at
        OR OLD.terminated_at IS DISTINCT FROM NEW.terminated_at
        OR OLD.frozen_at IS DISTINCT FROM NEW.frozen_at
    ) EXECUTE FUNCTION advance_record_node_lifecycle_stamp();

CREATE OR REPLACE TRIGGER records_touch_header_clock
    BEFORE UPDATE OF title, type_id, status, flow_key, archived_at, deleted_at,
        terminated_at, terminated_by_member_id, termination_reason_id, termination_note,
        frozen_at, frozen_by_member_id, freeze_note,
        business_line_id, business_line_space_id, planned_start_date, planned_due_date,
        estimate_minutes, number_series_id, record_number ON records
    FOR EACH ROW WHEN (
        ROW(OLD.title, OLD.type_id, OLD.status, OLD.flow_key, OLD.archived_at, OLD.deleted_at,
            OLD.terminated_at, OLD.terminated_by_member_id, OLD.termination_reason_id, OLD.termination_note,
            OLD.frozen_at, OLD.frozen_by_member_id, OLD.freeze_note,
            OLD.business_line_id, OLD.business_line_space_id, OLD.planned_start_date, OLD.planned_due_date,
            OLD.estimate_minutes, OLD.number_series_id, OLD.record_number)
        IS DISTINCT FROM
        ROW(NEW.title, NEW.type_id, NEW.status, NEW.flow_key, NEW.archived_at, NEW.deleted_at,
            NEW.terminated_at, NEW.terminated_by_member_id, NEW.termination_reason_id, NEW.termination_note,
            NEW.frozen_at, NEW.frozen_by_member_id, NEW.freeze_note,
            NEW.business_line_id, NEW.business_line_space_id, NEW.planned_start_date, NEW.planned_due_date,
            NEW.estimate_minutes, NEW.number_series_id, NEW.record_number)
    ) EXECUTE FUNCTION touch_record_header_clock();

CREATE OR REPLACE FUNCTION enqueue_cross_project_node_start_jobs(source_tenant text, source_project text, source_record uuid, source_node text) RETURNS void
    LANGUAGE sql
    AS $$
    INSERT INTO cross_project_node_start_jobs (tenant_id, project_id, record_id)
    SELECT DISTINCT source_tenant, dependency.target_project_id, dependency.target_record_id
    FROM cross_project_plan_dependencies dependency
    JOIN records origin ON (origin.tenant_id, origin.project_id, origin.id)
        = (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id)
    JOIN records target ON (target.tenant_id, target.project_id, target.id)
        = (dependency.tenant_id, dependency.target_project_id, dependency.target_record_id)
    WHERE origin.deleted_at IS NULL AND target.deleted_at IS NULL
      AND target.terminated_at IS NULL AND target.frozen_at IS NULL
      AND (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id, dependency.predecessor_node_id)
        = (source_tenant, source_project, source_record, source_node)
        AND ((dependency.kind = 'finish_to_start' AND dependency.target_node_id <> '') OR EXISTS (
            SELECT 1 FROM records receiver
            JOIN project_record_flows pin ON (pin.tenant_id, pin.project_id, pin.config_revision, pin.type_id, pin.flow_key)
                = (receiver.tenant_id, receiver.project_id, receiver.flow_config_revision, receiver.type_id, receiver.flow_key)
            CROSS JOIN LATERAL jsonb_array_elements(pin.snapshot#>'{nodeFlow,nodes}') node(item)
            WHERE (receiver.tenant_id, receiver.project_id, receiver.id)
                = (dependency.tenant_id, dependency.target_project_id, dependency.target_record_id)
                AND receiver.archived_at IS NULL AND receiver.terminated_at IS NULL AND receiver.frozen_at IS NULL
                AND (dependency.target_node_id = '' OR node.item->>'id' = dependency.target_node_id)
                AND node.item->>'autoCompleteOnDeliverables' = 'true'
        ));
$$;

ALTER TABLE member_follower_notifications
    DROP CONSTRAINT IF EXISTS member_follower_notifications_event_type_check,
    ADD CONSTRAINT member_follower_notifications_event_type_check CHECK (event_type IN (
        'work_item.status_changed', 'work_item.workflow_migrated', 'work_item.type_changed',
        'work_item.node_completed', 'work_item.node_returned',
        'work_item.assignees_changed', 'work_item.node_assignees_changed', 'work_item.roles_changed',
        'work_item.comment_created', 'work_item.archived', 'work_item.restored',
        'work_item.terminated', 'work_item.resumed', 'work_item.frozen', 'work_item.unfrozen',
        'work_item.deleted', 'work_item.recovered')) NOT VALID;

ALTER TABLE member_follower_notifications
    VALIDATE CONSTRAINT member_follower_notifications_event_type_check;
