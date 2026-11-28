-- Manager checks are tenant-local and require active members at every hop.
-- Candidate rosters replace the stored rosters only for the work item being previewed.
CREATE FUNCTION project_record_manager_audience_allows(scope_tenant text, scope_project text, scope_record_id text,
    creator text, viewer text, selectors jsonb, candidate_assignee_ids text[], candidate_role_assignments jsonb)
RETURNS boolean LANGUAGE sql STABLE AS $$
    WITH RECURSIVE source_limits AS (
        SELECT source.member_id, max(CASE WHEN selector->>'scope' = 'direct' THEN 1 ELSE 32 END) AS max_depth
        FROM jsonb_array_elements(selectors) AS alternatives(selector)
        CROSS JOIN LATERAL (
            SELECT creator AS member_id WHERE selector->>'source' = 'creator'
            UNION ALL
            SELECT assignment.member_id FROM record_assignees assignment
            WHERE selector->>'source' = 'assignee' AND candidate_assignee_ids IS NULL
                AND (assignment.tenant_id, assignment.project_id, assignment.record_id) =
                    (scope_tenant, scope_project, scope_record_id)
            UNION ALL
            SELECT unnest(candidate_assignee_ids) WHERE selector->>'source' = 'assignee'
            UNION ALL
            SELECT assignment.member_id FROM record_role_assignments assignment
            WHERE selector->>'source' = 'role' AND candidate_role_assignments IS NULL
                AND (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.role_id) =
                    (scope_tenant, scope_project, scope_record_id, selector->>'roleId')
            UNION ALL
            SELECT jsonb_array_elements_text(COALESCE(NULLIF(candidate_role_assignments->(selector->>'roleId'), 'null'::jsonb), '[]'::jsonb))
            WHERE selector->>'source' = 'role'
        ) AS source
        WHERE selector->>'scope' IN ('direct', 'chain')
        GROUP BY source.member_id
    ), manager_chain(member_id, depth, max_depth, visited) AS (
        SELECT member.id, 0, source.max_depth, ARRAY[member.id]
        FROM source_limits source
        JOIN tenant_members member ON (member.tenant_id, member.id) = (scope_tenant, source.member_id)
        WHERE member.disabled_at IS NULL AND NULLIF(viewer, '') IS NOT NULL
        UNION ALL
        SELECT manager.id, chain.depth + 1, chain.max_depth, array_append(chain.visited, manager.id)
        FROM manager_chain chain
        JOIN tenant_member_reporting_lines line ON (line.tenant_id, line.member_id) = (scope_tenant, chain.member_id)
        JOIN tenant_members manager ON (manager.tenant_id, manager.id) = (line.tenant_id, line.manager_id)
        WHERE chain.depth < chain.max_depth AND manager.disabled_at IS NULL
            AND NOT manager.id = ANY(chain.visited)
    )
    SELECT EXISTS (SELECT 1 FROM manager_chain WHERE member_id = viewer AND depth > 0)
$$;

-- The ancestry array starts with the record being read. A valid proof can
-- proceed through four relation edges, without visiting any record twice.
CREATE FUNCTION project_record_audience_path_allows_with_candidate(scope_tenant text, scope_project text, scope_record_id text,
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
                WHERE peer.archived_at IS NULL AND NOT (peer.id = ANY(ancestry))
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

-- Existing readers and recursive peer checks always use their own stored rosters.
CREATE OR REPLACE FUNCTION project_record_audience_path_allows(scope_tenant text, scope_project text, scope_record_id text,
    creator text, scope_attributes jsonb, audience_rules jsonb, viewer text, ancestry text[])
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT project_record_audience_path_allows_with_candidate(scope_tenant, scope_project, scope_record_id,
        creator, scope_attributes, audience_rules, viewer, ancestry, NULL, NULL, NULL)
$$;
