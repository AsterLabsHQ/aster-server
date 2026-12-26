-- aster:phase=expand
-- The shared history reads the newest changes of a whole project.
CREATE INDEX audit_events_work_item_history_by_project
    ON audit_events USING btree (tenant_id, project_id, occurred_at, id);
