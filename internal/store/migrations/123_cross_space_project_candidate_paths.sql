CREATE FUNCTION cross_space_candidate_path_mediators(
    path_tenant text, hop_id text, endpoint_project text, endpoint_record text,
    endpoint_space text, endpoint_type text, endpoint_template text, endpoint_definition_project text,
    endpoint_workflow text, draft_links jsonb, fresh_endpoint boolean
) RETURNS TABLE (mediator_project_id text, mediator_record_id text) LANGUAGE sql STABLE PARALLEL SAFE AS $$
    WITH direction AS (
        SELECT true AS outbound, rel.target_space_id AS space_id, rel.target_type_id AS type_id,
            rel.target_project_id AS project_id, rel.target_template_id AS template_id, rel.target_workflow_ids AS workflow_ids
        FROM cross_space_relations rel
        WHERE (rel.tenant_id, rel.id, rel.source_space_id, rel.source_type_id) =
            (path_tenant, hop_id, endpoint_space, endpoint_type)
          AND rel.state = 'active'
          AND rel.source_project_id IS NOT DISTINCT FROM NULLIF(endpoint_definition_project, '')
          AND rel.source_template_id IS NOT DISTINCT FROM NULLIF(endpoint_template, '')
          AND (cardinality(rel.source_workflow_ids) = 0 OR endpoint_workflow = ANY(rel.source_workflow_ids))
        UNION ALL
        SELECT false, rel.source_space_id, rel.source_type_id,
            rel.source_project_id, rel.source_template_id, rel.source_workflow_ids
        FROM cross_space_relations rel
        WHERE (rel.tenant_id, rel.id, rel.target_space_id, rel.target_type_id) =
            (path_tenant, hop_id, endpoint_space, endpoint_type)
          AND rel.state = 'active'
          AND rel.target_project_id IS NOT DISTINCT FROM NULLIF(endpoint_definition_project, '')
          AND rel.target_template_id IS NOT DISTINCT FROM NULLIF(endpoint_template, '')
          AND (cardinality(rel.target_workflow_ids) = 0 OR endpoint_workflow = ANY(rel.target_workflow_ids))
    )
    SELECT mediator.project_id, mediator.id
    FROM direction
    CROSS JOIN LATERAL (
        SELECT edge.target_project_id, edge.target_record_id
        FROM cross_space_record_links edge
        WHERE direction.outbound AND endpoint_record <> ''
          AND (edge.tenant_id, edge.relation_id, edge.source_project_id, edge.source_record_id) =
              (path_tenant, hop_id, endpoint_project, endpoint_record)
        UNION ALL
        SELECT edge.source_project_id, edge.source_record_id
        FROM cross_space_record_links edge
        WHERE NOT direction.outbound AND endpoint_record <> ''
          AND (edge.tenant_id, edge.relation_id, edge.target_project_id, edge.target_record_id) =
              (path_tenant, hop_id, endpoint_project, endpoint_record)
        UNION ALL
        SELECT item->>'projectId', item->>'recordId'
        FROM jsonb_array_elements(COALESCE(draft_links->hop_id, '[]'::jsonb)) AS submitted(item)
        WHERE endpoint_record = ''
    ) AS endpoint(project_id, record_id)
    JOIN records mediator ON (mediator.tenant_id, mediator.project_id, mediator.id, mediator.type_id) =
        (path_tenant, endpoint.project_id, endpoint.record_id, direction.type_id)
    JOIN projects project ON (project.tenant_id, project.id, project.space_id) =
        (mediator.tenant_id, mediator.project_id, direction.space_id)
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) =
        (mediator.tenant_id, mediator.project_id, mediator.type_id)
    JOIN project_config_revisions pinned ON (pinned.tenant_id, pinned.project_id, pinned.revision) =
        (mediator.tenant_id, mediator.project_id, COALESCE(mediator.flow_config_revision, mediator.config_revision))
    WHERE mediator.archived_at IS NULL AND NOT kind.disabled
      AND (NULLIF(endpoint_definition_project, '') IS NULL OR (
          endpoint_project = endpoint_definition_project AND
          cross_space_project_definition_revision(path_tenant, endpoint_space, endpoint_project) IS NOT NULL
      ))
      AND cross_space_definition_matches_pin(direction.project_id, direction.template_id,
          pinned.project_id, pinned.definition_project_revision, pinned.definition_template_id, pinned.space_release_revision)
      AND (direction.project_id IS NULL OR
          cross_space_project_definition_revision(path_tenant, direction.space_id, direction.project_id) IS NOT NULL)
      AND (cardinality(direction.workflow_ids) = 0 OR mediator.flow_key = ANY(direction.workflow_ids))
      -- An unchecked path-dependent edge cannot establish another fresh edge.
      AND (NOT fresh_endpoint OR NOT EXISTS (
          SELECT 1 FROM project_cross_space_field_bindings binding
          WHERE binding.tenant_id = path_tenant AND binding.relation_id = hop_id AND binding.candidate_scope ? 'sharedPath'
            AND ((binding.project_id, binding.type_id) = (endpoint_project, endpoint_type)
              OR (binding.project_id, binding.type_id) = (mediator.project_id, mediator.type_id))
      ))
$$;

CREATE OR REPLACE FUNCTION cross_space_candidate_path_mediators(
    path_tenant text, hop_id text, endpoint_project text, endpoint_record text,
    endpoint_space text, endpoint_type text, endpoint_template text, endpoint_workflow text,
    draft_links jsonb, fresh_endpoint boolean
) RETURNS TABLE (mediator_project_id text, mediator_record_id text) LANGUAGE sql STABLE PARALLEL SAFE AS $$
    SELECT * FROM cross_space_candidate_path_mediators(path_tenant, hop_id, endpoint_project, endpoint_record,
        endpoint_space, endpoint_type, endpoint_template, NULL::text, endpoint_workflow, draft_links, fresh_endpoint)
$$;
