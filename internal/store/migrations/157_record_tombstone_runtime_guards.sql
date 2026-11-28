-- Deleted peers cannot prove related-participant visibility.
CREATE OR REPLACE FUNCTION project_record_audience_path_allows_with_candidate(scope_tenant text, scope_project text, scope_record_id text,
    creator text, scope_attributes jsonb, audience_rules jsonb, viewer text, ancestry text[],
    candidate_is_participant boolean, candidate_assignee_ids text[], candidate_role_assignments jsonb)
RETURNS boolean LANGUAGE plpgsql STABLE AS $$
DECLARE
    audience_rule jsonb;
BEGIN
    FOR audience_rule IN
        SELECT rule FROM jsonb_array_elements(audience_rules) AS rules(rule)
        WHERE project_record_visibility_rule_matches(scope_attributes, rule)
    LOOP
        -- Every matching rule has at least one restriction and applications
        -- have no member identity. This also short-circuits customer events.
        IF NULLIF(viewer, '') IS NULL THEN
            RETURN false;
        END IF;

        IF audience_rule->'participants' = 'true'::jsonb AND NOT COALESCE(candidate_is_participant,
            project_record_is_participant(scope_tenant, scope_project, scope_record_id, creator, viewer)) THEN
            RETURN false;
        END IF;

        IF jsonb_array_length(COALESCE(audience_rule->'groupIds', '[]'::jsonb)) > 0 AND NOT EXISTS (
            SELECT 1 FROM tenant_permission_groups g
            JOIN tenant_permission_group_effective_members roster
                ON (roster.tenant_id, roster.group_id) = (g.tenant_id, g.id)
            JOIN tenant_members member
                ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
            WHERE g.tenant_id = scope_tenant AND g.active AND member.disabled_at IS NULL
                AND permission_group_space_allows(g.tenant_id, g.space_id, scope_project, NULL, viewer)
                AND roster.member_id = viewer AND (audience_rule->'groupIds') ? g.id
        ) THEN
            RETURN false;
        END IF;

        IF audience_rule ? 'managersOf' THEN
            IF jsonb_typeof(audience_rule->'managersOf') IS DISTINCT FROM 'array' THEN
                RETURN false;
            END IF;
            IF jsonb_array_length(audience_rule->'managersOf') > 0 AND NOT project_record_manager_audience_allows(
                scope_tenant, scope_project, scope_record_id, creator, viewer, audience_rule->'managersOf',
                candidate_assignee_ids, candidate_role_assignments) THEN
                RETURN false;
            END IF;
        END IF;

        IF jsonb_array_length(COALESCE(audience_rule->'relatedParticipants', '[]'::jsonb)) > 0 THEN
            IF cardinality(ancestry) > 4 THEN
                RETURN false;
            END IF;

            IF NOT EXISTS (
                SELECT 1
                FROM jsonb_array_elements(audience_rule->'relatedParticipants') AS alternatives(selector)
                JOIN relation_defs definition
                    ON (definition.tenant_id, definition.project_id, definition.id) =
                       (scope_tenant, scope_project, selector->>'relationId')
                CROSS JOIN LATERAL (
                    SELECT link.target_id AS peer_id, definition.target_type_id AS peer_type_id, true AS forward
                    FROM record_links link
                    WHERE selector->>'direction' = 'forward'
                        AND (link.tenant_id, link.project_id, link.relation_id, link.source_id) =
                            (scope_tenant, scope_project, definition.id, scope_record_id)
                        AND (link.source_type_id, link.target_type_id) = (definition.source_type_id, definition.target_type_id)
                    UNION ALL
                    SELECT link.source_id, definition.source_type_id, false
                    FROM record_links link
                    WHERE selector->>'direction' = 'reverse'
                        AND (link.tenant_id, link.project_id, link.relation_id, link.target_id) =
                            (scope_tenant, scope_project, definition.id, scope_record_id)
                        AND (link.source_type_id, link.target_type_id) = (definition.source_type_id, definition.target_type_id)
                ) AS edge
                JOIN records peer
                    ON (peer.tenant_id, peer.project_id, peer.type_id, peer.id) =
                       (scope_tenant, scope_project, edge.peer_type_id, edge.peer_id)
                JOIN entity_types peer_type
                    ON (peer_type.tenant_id, peer_type.project_id, peer_type.id) =
                       (scope_tenant, scope_project, peer.type_id)
                WHERE peer.archived_at IS NULL AND peer.deleted_at IS NULL AND NOT (peer.id = ANY(ancestry))
                    AND (definition.target_field_id IS NULL OR (
                        (CASE WHEN edge.forward THEN peer.attributes ELSE scope_attributes END)->>definition.target_field_id
                        = definition.target_option_id
                    ))
                    AND (peer_type.visibility = 'project' OR project_record_is_participant(
                        scope_tenant, scope_project, peer.id, peer.created_by_member_id, viewer))
                    AND (cardinality(peer_type.read_group_ids) = 0 OR EXISTS (
                        SELECT 1 FROM tenant_permission_groups g
                        JOIN tenant_permission_group_effective_members roster
                            ON (roster.tenant_id, roster.group_id) = (g.tenant_id, g.id)
                        JOIN tenant_members member
                            ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
                        WHERE g.tenant_id = scope_tenant AND g.active AND member.disabled_at IS NULL
                            AND permission_group_space_allows(g.tenant_id, g.space_id, scope_project, NULL, viewer)
                            AND roster.member_id = viewer AND g.id = ANY(peer_type.read_group_ids)
                    ))
                    AND CASE WHEN jsonb_array_length(COALESCE(selector->'roleIds', '[]'::jsonb)) = 0 THEN
                        project_record_is_participant(scope_tenant, scope_project, peer.id, peer.created_by_member_id, viewer)
                    ELSE EXISTS (
                        SELECT 1 FROM record_role_assignments assignment
                        WHERE (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.member_id) =
                              (scope_tenant, scope_project, peer.id, viewer)
                            AND (selector->'roleIds') ? assignment.role_id
                    ) END
                    AND CASE WHEN peer_type.visibility_rules = '[]'::jsonb THEN true ELSE
                        project_record_audience_path_allows(scope_tenant, scope_project, peer.id, peer.created_by_member_id,
                            peer.attributes, peer_type.visibility_rules, viewer, array_append(ancestry, peer.id))
                    END
            ) THEN
                RETURN false;
            END IF;
        END IF;
    END LOOP;

    RETURN true;
END;
$$;

-- A tombstoned work item cannot mediate a live cross-space field candidate.
CREATE OR REPLACE FUNCTION cross_space_candidate_path_mediators(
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
    WHERE mediator.archived_at IS NULL AND mediator.deleted_at IS NULL AND NOT kind.disabled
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

-- Keep archived-receiver behavior and suppress both wake modes for deleted endpoints.
CREATE OR REPLACE FUNCTION enqueue_cross_project_node_start_jobs(
    source_tenant text, source_project text, source_record text, source_node text
) RETURNS void LANGUAGE sql AS $$
    INSERT INTO cross_project_node_start_jobs (tenant_id, project_id, record_id)
    SELECT DISTINCT source_tenant, dependency.target_project_id, dependency.target_record_id
    FROM cross_project_plan_dependencies dependency
    JOIN records origin ON (origin.tenant_id, origin.project_id, origin.id)
        = (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id)
    JOIN records target ON (target.tenant_id, target.project_id, target.id)
        = (dependency.tenant_id, dependency.target_project_id, dependency.target_record_id)
    WHERE origin.deleted_at IS NULL AND target.deleted_at IS NULL
      AND (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id, dependency.predecessor_node_id)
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

-- Remove deadline date projections on deletion and rebuild them only for active restored work items.
CREATE OR REPLACE FUNCTION sync_automation_record_date_values()
RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    projection text := format('%I.automation_record_date_values', TG_TABLE_SCHEMA);
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF (OLD.attributes, OLD.type_id, (OLD.archived_at IS NULL AND OLD.deleted_at IS NULL))
            IS NOT DISTINCT FROM (NEW.attributes, NEW.type_id, (NEW.archived_at IS NULL AND NEW.deleted_at IS NULL)) THEN
            IF OLD.system_id IS DISTINCT FROM NEW.system_id THEN
                EXECUTE 'UPDATE ' || projection || '
                    SET record_system_id = $4 WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)'
                    USING NEW.tenant_id, NEW.project_id, NEW.id, NEW.system_id;
            END IF;
            RETURN NEW;
        END IF;
        EXECUTE 'DELETE FROM ' || projection || ' WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)'
            USING NEW.tenant_id, NEW.project_id, NEW.id;
    END IF;
    IF NEW.archived_at IS NULL AND NEW.deleted_at IS NULL AND NEW.attributes <> '{}'::jsonb THEN
        EXECUTE format('INSERT INTO %s (tenant_id, project_id, type_id, record_id, field_id, value_date, record_system_id)
            SELECT $1, $2, $3, $4, dates.field_id, dates.value_date, $5
            FROM %I.automation_extract_iso_date_attributes($6) dates', projection, TG_TABLE_SCHEMA)
            USING NEW.tenant_id, NEW.project_id, NEW.type_id, NEW.id, NEW.system_id, NEW.attributes;
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER records_sync_automation_date_values ON records;

CREATE TRIGGER records_sync_automation_date_values
    AFTER INSERT OR UPDATE OF attributes, type_id, archived_at, deleted_at, system_id ON records
    FOR EACH ROW EXECUTE FUNCTION sync_automation_record_date_values();
