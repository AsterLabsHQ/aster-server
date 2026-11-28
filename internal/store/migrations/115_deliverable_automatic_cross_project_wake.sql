CREATE OR REPLACE FUNCTION enqueue_cross_project_node_start_jobs(
    source_tenant text, source_project text, source_record text, source_node text
) RETURNS void LANGUAGE sql AS $$
    INSERT INTO cross_project_node_start_jobs (tenant_id, project_id, record_id)
    SELECT DISTINCT source_tenant, dependency.target_project_id, dependency.target_record_id
    FROM cross_project_plan_dependencies dependency
    WHERE (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id, dependency.predecessor_node_id)
        = (source_tenant, source_project, source_record, source_node)
        AND ((dependency.kind = 'finish_to_start' AND dependency.target_node_id <> '') OR EXISTS (
            SELECT 1 FROM records receiver
            JOIN project_record_flows pin ON (pin.tenant_id, pin.project_id, pin.config_revision, pin.type_id, pin.flow_key)
                = (receiver.tenant_id, receiver.project_id, receiver.flow_config_revision, receiver.type_id, receiver.flow_key)
            CROSS JOIN LATERAL jsonb_array_elements(pin.snapshot#>'{nodeFlow,nodes}') node(item)
            WHERE (receiver.tenant_id, receiver.project_id, receiver.id)
                = (dependency.tenant_id, dependency.target_project_id, dependency.target_record_id)
                AND receiver.archived_at IS NULL
                AND (dependency.target_node_id = '' OR node.item->>'id' = dependency.target_node_id)
                AND node.item->>'autoCompleteOnDeliverables' = 'true'
        ));
$$;
