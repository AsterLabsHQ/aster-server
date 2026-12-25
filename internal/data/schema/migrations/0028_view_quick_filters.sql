-- aster:phase=expand
-- aster:no-transaction=true
CREATE INDEX CONCURRENTLY audit_events_work_item_history_by_project
    ON audit_events USING btree (tenant_id, project_id, occurred_at, id);
