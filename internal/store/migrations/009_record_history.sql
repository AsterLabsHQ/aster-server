ALTER TABLE audit_events ADD COLUMN private_changes jsonb
    CHECK (private_changes IS NULL OR jsonb_typeof(private_changes) = 'array');

CREATE INDEX audit_record_history ON audit_events (tenant_id, project_id, resource_id, occurred_at DESC, id DESC)
    WHERE resource_type = 'work_item';

CREATE INDEX audit_link_source_history ON audit_events (tenant_id, project_id, (details->>'sourceId'), occurred_at DESC, id DESC)
    WHERE resource_type = 'record_link' AND event_type IN ('work_item.linked', 'work_item.unlinked');

CREATE INDEX audit_link_target_history ON audit_events (tenant_id, project_id, (details->>'targetId'), occurred_at DESC, id DESC)
    WHERE resource_type = 'record_link' AND event_type IN ('work_item.linked', 'work_item.unlinked');
