ALTER TABLE panorama_metric_charts
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN deleted_by_member_id text,
    ADD CONSTRAINT panorama_metric_chart_deleted_actor_fk FOREIGN KEY (tenant_id, deleted_by_member_id)
        REFERENCES tenant_members (tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    ADD CONSTRAINT panorama_metric_chart_deleted_actor_requires_time CHECK (deleted_at IS NOT NULL OR deleted_by_member_id IS NULL);

CREATE INDEX panorama_metric_charts_active ON panorama_metric_charts (tenant_id, view_id)
    WHERE deleted_at IS NULL;
CREATE INDEX panorama_metric_charts_by_deletion ON panorama_metric_charts (tenant_id, view_id, deleted_at DESC, id DESC)
    WHERE deleted_at IS NOT NULL;
