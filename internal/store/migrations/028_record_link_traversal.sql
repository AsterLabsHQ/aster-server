CREATE INDEX record_links_by_source_anchor ON record_links
    (tenant_id, project_id, source_id, relation_id COLLATE "C", target_id COLLATE "C");

CREATE INDEX record_links_by_target_anchor ON record_links
    (tenant_id, project_id, target_id, relation_id COLLATE "C", source_id COLLATE "C");
