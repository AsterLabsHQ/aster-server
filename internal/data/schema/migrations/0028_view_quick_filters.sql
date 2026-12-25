-- aster:phase=expand
-- Project-wide chronological index for bounded multi-item work-item history queries.
CREATE INDEX audit_events_work_item_history_by_project
    ON audit_events USING btree (tenant_id, project_id, occurred_at DESC, id DESC)
    WHERE resource_type IN ('work_item', 'record_comment', 'record_link');
