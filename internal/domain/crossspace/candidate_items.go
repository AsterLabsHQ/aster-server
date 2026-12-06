package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/crossspacekit"
	platformdb "ones.local/backend/internal/platform/db"
)

const crossSpaceMemberProjectsSQL = `accessible_projects AS NOT MATERIALIZED (
	SELECT p.id, p.name, p.space_id, p.current_config_revision, m.role = 'admin' AS admin, m.role IN ('admin', 'editor') AS editor
	FROM active_projects p JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
	WHERE p.tenant_id = $1 AND m.member_id = $2 AND p.current_config_revision IS NOT NULL)`

const crossSpaceApplicationProjectsSQL = `accessible_projects AS NOT MATERIALIZED (
	SELECT p.id, p.name, p.space_id, p.current_config_revision, false AS admin, g.role = 'editor' AS editor
	FROM active_projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
	WHERE p.tenant_id = $1 AND g.installation_id = $2 AND p.current_config_revision IS NOT NULL)`

const candidateSelectSQL = `, anchor_record AS (
	SELECT CASE WHEN $18::uuid IS NULL THEN NULLIF($19, '')::jsonb ELSE
		(SELECT attributes FROM records WHERE (tenant_id, project_id, id) = ($1, $12, $18)) END AS attributes
) SELECT
	r.id,r.type_id,r.title,r.status,r.revision,project.id,project.name,project.space_id,
	CASE WHEN $18::uuid IS NULL THEN to_jsonb(ARRAY(
		SELECT DISTINCT dependency.id COLLATE "C" FROM (VALUES
			(anchor_binding.candidate_scope->'sharedPath'->>'sourceRelationId'),
			(peer_binding.candidate_scope->'sharedPath'->>'targetRelationId')
		) AS dependency(id)
		WHERE NULLIF($22, '')::jsonb ? dependency.id ORDER BY 1
	)) ELSE '[]'::jsonb END
	FROM accessible_projects project JOIN records r ON (r.tenant_id,r.project_id) = ($1,project.id)
	CROSS JOIN anchor_record
	CROSS JOIN LATERAL (SELECT $26::jsonpath AS path, $27::jsonb AS predicates) filter_params
	JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = (r.tenant_id,r.project_id,r.type_id)
	LEFT JOIN project_cross_space_field_bindings anchor_binding ON (anchor_binding.tenant_id, anchor_binding.project_id,
		anchor_binding.type_id, anchor_binding.relation_id) = ($1, $12, $13, $14)
	LEFT JOIN project_cross_space_field_bindings peer_binding ON (peer_binding.tenant_id, peer_binding.project_id,
		peer_binding.type_id, peer_binding.relation_id) = (r.tenant_id, r.project_id, r.type_id, $14)
	WHERE project.space_id = $3 AND project.id = $5 AND r.type_id = $4 AND r.archived_at IS NULL AND NOT kind.disabled
	AND (NOT $11::boolean OR project.editor)
	AND (cardinality($6::text[]) = 0 OR r.flow_key = ANY($6))
	AND ($7 = '' OR strpos(lower(r.title), lower($7)) > 0)
	AND ($9::uuid IS NULL OR (project.id COLLATE "C",r.id) > ($8,$9))`

const candidateUpdatePolicyStart = `
	AND ($23::text = '' OR CASE WHEN $24::boolean THEN
		COALESCE(jsonb_typeof(kind.action_policy->'update') <> 'object', true)
		OR (kind.action_policy->'update')->'applications' = 'true'::jsonb
	ELSE project.admin OR COALESCE(jsonb_typeof(kind.action_policy->'update') <> 'object', true)
		OR ((kind.action_policy->'update')->'projectEditors' = 'true'::jsonb AND project.editor)
		OR ((kind.action_policy->'update')->'creator' = 'true'::jsonb AND r.created_by_member_id = $25)
		OR ((kind.action_policy->'update')->'assignees' = 'true'::jsonb AND EXISTS (
			SELECT 1 FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id) = (r.tenant_id,r.project_id,r.id,$25)))
		OR EXISTS (SELECT 1 FROM record_role_assignments a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id) = (r.tenant_id,r.project_id,r.id,$25)
			AND ((kind.action_policy->'update')->'roleIds') ? a.role_id)
		OR (`

const candidateScopeSQL = `) END)
	AND ($23::text = '' OR NOT EXISTS (
		SELECT 1 FROM cross_space_record_links linked
		WHERE (linked.tenant_id, linked.relation_id) = ($1, $14)
		AND (linked.source_project_id, linked.source_record_id, linked.target_project_id, linked.target_record_id) =
			(CASE WHEN $23 = 'outbound' THEN $12 ELSE r.project_id END, CASE WHEN $23 = 'outbound' THEN $18 ELSE r.id END,
			 CASE WHEN $23 = 'outbound' THEN r.project_id ELSE $12 END, CASE WHEN $23 = 'outbound' THEN r.id ELSE $18 END)))
	AND cross_space_candidate_scope_allows(anchor_binding.candidate_scope, $15, r.status, r.title,
		r.tenant_id, r.project_id, r.type_id, r.attributes, $12, $13, anchor_record.attributes)
	AND cross_space_candidate_scope_allows(peer_binding.candidate_scope, COALESCE(r.business_line_id, ''), $16, $17,
		$1, $12, $13, anchor_record.attributes, r.project_id, r.type_id, r.attributes)
	AND NOT EXISTS (
		SELECT 1 FROM (VALUES
			(anchor_binding.candidate_scope, $12::text, $18::uuid, $20::text, $13::text, $21::text, NULLIF($22,'')::jsonb, $18::uuid IS NULL,
			 r.project_id, r.id, project.space_id, r.type_id, r.flow_key, NULL::jsonb, false),
			(peer_binding.candidate_scope, r.project_id, r.id, project.space_id, r.type_id, r.flow_key, NULL::jsonb, false,
			 $12::text, $18::uuid, $20::text, $13::text, $21::text, NULLIF($22,'')::jsonb, $18::uuid IS NULL)
		) j(scope,source_project,source_record,source_space,source_type,source_workflow,source_draft,source_fresh,
			target_project,target_record,target_space,target_type,target_workflow,target_draft,target_fresh)
		CROSS JOIN LATERAL (SELECT j.scope->'sharedPath'->>'sourceRelationId' AS source, j.scope->'sharedPath'->>'targetRelationId' AS target) hop
		WHERE COALESCE(j.scope ? 'sharedPath', false)
		AND NOT COALESCE(($14 <> hop.source AND $14 <> hop.target AND hop.source <> hop.target AND EXISTS (
			SELECT 1 FROM cross_space_candidate_path_mediators($1,hop.source,j.source_project,j.source_record,j.source_space,j.source_type,
				j.source_workflow,j.source_draft,j.source_fresh) source_hop
			JOIN LATERAL cross_space_candidate_path_mediators($1,hop.target,j.target_project,j.target_record,j.target_space,j.target_type,
				j.target_workflow,j.target_draft,j.target_fresh) target_hop USING (mediator_project_id,mediator_record_id)
			JOIN accessible_projects mediator_grant ON mediator_grant.id = source_hop.mediator_project_id
			JOIN records mediator ON (mediator.tenant_id,mediator.project_id,mediator.id) = ($1,source_hop.mediator_project_id,source_hop.mediator_record_id)
			WHERE `

const candidateScopeEnd = `)), false))
	AND `

func (s *Service) crossSpaceCandidateItems(ctx context.Context, tx *sql.Tx, actor actor, anchor crossspacekit.LinkRecord, relationID string,
	target CrossSpaceRelationEndpoint, search string, position crossspacekit.CursorPosition, limit int, scope string, requireEditor bool,
	excludeLinkedDirection string, filter *crossspacekit.CrossSpaceRelatedViewFilter) (CrossSpaceCandidatePage, error) {
	workflowIDs := target.WorkflowIDs
	if workflowIDs == nil {
		workflowIDs = []string{}
	}
	path, predicates, err := encodeRelatedFieldPredicate(filter, s.collaborators.LinkRead.FilterOperand)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	identity, member := actor.MemberID, actor.MemberID
	if actor.IsApplication() {
		identity, member = actor.InstallationID, ""
	}
	args := []any{actor.TenantID, identity, target.SpaceID, target.TypeID, target.ProjectID, workflowIDs, search, position.ProjectID,
		sql.NullString{String: position.ID, Valid: position.ID != ""}, limit + 1, requireEditor,
		anchor.ProjectID, anchor.TypeID, relationID, anchor.BusinessLineID, anchor.Status, anchor.Title,
		sql.NullString{String: anchor.ID, Valid: anchor.ID != ""}, string(anchor.DraftValues), anchor.SpaceID,
		anchor.FlowKey, string(anchor.DraftPathLinks), excludeLinkedDirection, actor.IsApplication(), member, path, predicates}
	remainder := candidateSelectSQL + candidateUpdatePolicyStart +
		authzsql.ActivePermissionGroup(authzsql.Ref("r.tenant_id"), authzsql.Ref("r.project_id"), authzsql.Param(25),
			authzsql.CandidateActionGroupIDs(authzsql.ActionPolicy(authzsql.Table("kind"), authzsql.Update).Parenthesized())) +
		candidateScopeSQL + authzsql.RowVisible(authzsql.Table("mediator"), authzsql.Param(25), authzsql.Ref("mediator_grant.admin"), authzsql.NotDeleted) +
		candidateScopeEnd + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(25), authzsql.Ref("project.admin"), authzsql.NotDeleted) +
		` AND (filter_params.path IS NULL OR ` + relatedFieldPredicateStart +
		authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(25), authzsql.Ref("project.admin")) +
		relatedFieldPredicateCompare + `) ORDER BY project.id COLLATE "C",r.id LIMIT $10`
	var rows *sql.Rows
	if actor.IsApplication() {
		rows, err = tx.QueryContext(ctx, `WITH `+crossSpaceApplicationProjectsSQL+remainder, args...)
	} else {
		rows, err = tx.QueryContext(ctx, `WITH `+crossSpaceMemberProjectsSQL+remainder, args...)
	}
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	items, err := platformdb.ScanRows(rows, scanCrossSpaceLinkCandidate)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	page := CrossSpaceCandidatePage{Items: items[:min(len(items), limit)]}
	if len(items) > limit {
		last := items[limit-1]
		page.NextCursor = crossspacekit.EncodeCursor(scope, last.ProjectID, last.ID)
	}
	return page, nil
}

func scanCrossSpaceLinkCandidate(row platformdb.RowScanner) (crossspacekit.CrossSpaceRecordEndpoint, error) {
	var record crossspacekit.CrossSpaceRecordEndpoint
	var paths []byte
	if err := row.Scan(&record.ID, &record.TypeID, &record.Title, &record.Status, &record.Revision,
		&record.ProjectID, &record.ProjectName, &record.SpaceID, &paths); err != nil {
		return record, err
	}
	return record, json.Unmarshal(paths, &record.PathSourceRelationIDs)
}
