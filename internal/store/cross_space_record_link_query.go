package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

type CrossSpaceLinkQueryInput struct {
	Limit  int
	Cursor string
}

type CrossSpaceCandidateQueryInput struct {
	RelationID string
	Search     string
	Limit      int
	Cursor     string
}

type CrossSpaceLinkPage struct {
	Items      []CrossSpaceRecordLink `json:"items"`
	Relations  []CrossSpaceRelation   `json:"relations"`
	NextCursor string                 `json:"nextCursor,omitempty"`
}

type CrossSpaceCandidatePage struct {
	Items      []CrossSpaceRecordEndpoint `json:"items"`
	NextCursor string                     `json:"nextCursor,omitempty"`
}

type crossSpaceLinkPosition struct {
	Scope     string `json:"scope"`
	ProjectID string `json:"projectId,omitempty"`
	ID        string `json:"id"`
}

func crossSpaceCursorScope(actor Principal, projectID, recordID, relationID, search string, revisions ...string) string {
	data, _ := json.Marshal(append([]string{"cross_space_record_links", actor.TenantID, actor.MemberID,
		actor.AppID, actor.InstallationID, projectID, recordID, relationID, search}, revisions...))
	return recordQueryChecksum(data)
}

func decodeCrossSpaceCursor(value, scope string, forCandidates bool) (crossSpaceLinkPosition, error) {
	if value == "" {
		return crossSpaceLinkPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "跨空间关联分页标识无效")
	if len(value) > 1024 {
		return crossSpaceLinkPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return crossSpaceLinkPosition{}, invalidCursor
	}
	var position crossSpaceLinkPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope ||
		!configIdentifier.MatchString(position.ID) ||
		(forCandidates && (!configIdentifier.MatchString(position.ProjectID) || !ValidWorkItemID(position.ID))) ||
		(!forCandidates && position.ProjectID != "") {
		return crossSpaceLinkPosition{}, invalidCursor
	}
	return position, nil
}

func encodeCrossSpaceCursor(scope, projectID, id string) string {
	raw, _ := json.Marshal(crossSpaceLinkPosition{Scope: scope, ProjectID: projectID, ID: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func readCrossSpaceLinkAnchor(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string) (crossSpaceLinkRecord, error) {
	if actor.automation != nil {
		return crossSpaceLinkRecord{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) || !ValidWorkItemID(recordID) {
		return crossSpaceLinkRecord{}, invalid("invalid_cross_space_link", "跨空间关联或工作项标识无效")
	}
	_, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return crossSpaceLinkRecord{}, err
	}
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: admin}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return crossSpaceLinkRecord{}, err
	}
	return loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID, projectID, recordID)
}

func crossSpaceAccessibleProjects(actor Principal) (string, string, string) {
	if actor.IsApplication() {
		return `accessible_projects AS NOT MATERIALIZED (
			SELECT p.id, p.name, p.space_id, p.current_config_revision, false AS admin, g.role = 'editor' AS editor
			FROM active_projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
			WHERE p.tenant_id = $1 AND g.installation_id = $2 AND p.current_config_revision IS NOT NULL)`, actor.InstallationID, "''"
	}
	return `accessible_projects AS NOT MATERIALIZED (
		SELECT p.id, p.name, p.space_id, p.current_config_revision, m.role = 'admin' AS admin, m.role IN ('admin', 'editor') AS editor
		FROM active_projects p JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND m.member_id = $2 AND p.current_config_revision IS NOT NULL)`, actor.MemberID, "$2"
}

func scanCrossSpaceLinkItem(row scanner) (CrossSpaceRecordLink, error) {
	var link CrossSpaceRecordLink
	record := &link.Record
	err := row.Scan(&link.ID, &link.RelationID, &link.SourceProjectID, &link.SourceRecordID,
		&link.TargetProjectID, &link.TargetRecordID, &link.Direction,
		&record.ID, &record.TypeID, &record.Title, &record.Status, &record.Revision, &record.ProjectID, &record.ProjectName, &record.SpaceID)
	return link, err
}

func scanCrossSpaceLinkCandidate(row scanner) (CrossSpaceRecordEndpoint, error) {
	var record CrossSpaceRecordEndpoint
	var pathSourceRelations []byte
	if err := row.Scan(&record.ID, &record.TypeID, &record.Title, &record.Status, &record.Revision,
		&record.ProjectID, &record.ProjectName, &record.SpaceID, &pathSourceRelations); err != nil {
		return record, err
	}
	return record, json.Unmarshal(pathSourceRelations, &record.PathSourceRelationIDs)
}

func (s *Store) ListCrossSpaceRecordLinks(ctx context.Context, actor Principal, projectID, recordID string, input CrossSpaceLinkQueryInput) (CrossSpaceLinkPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	scope := crossSpaceCursorScope(actor, projectID, recordID, "", "")
	position, err := decodeCrossSpaceCursor(input.Cursor, scope, false)
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	defer tx.Rollback()
	anchor, err := readCrossSpaceLinkAnchor(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	page := CrossSpaceLinkPage{Items: []CrossSpaceRecordLink{}, Relations: []CrossSpaceRelation{}}
	if !anchor.hasDefinitionSource() {
		return page, tx.Commit()
	}
	page.Items, err = crossSpaceLinkItems(ctx, tx, actor, anchor, position.ID, limit+1)
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	if len(page.Items) > limit {
		page.NextCursor = encodeCrossSpaceCursor(scope, "", page.Items[limit-1].ID)
		page.Items = page.Items[:limit]
	}
	page.Relations, err = crossSpaceLinkOptions(ctx, tx, actor, anchor)
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	return page, tx.Commit()
}

func crossSpaceLinkItems(ctx context.Context, tx *sql.Tx, actor Principal, anchor crossSpaceLinkRecord, afterID string, limit int) ([]CrossSpaceRecordLink, error) {
	projects, identity, member := crossSpaceAccessibleProjects(actor)
	return queryRows(ctx, tx, scanCrossSpaceLinkItem, `WITH `+projects+` SELECT
		l.id, l.relation_id, l.source_project_id, l.source_record_id, l.target_project_id, l.target_record_id,
		CASE WHEN opposite.outbound THEN 'outbound' ELSE 'inbound' END,
		r.id, r.type_id, r.title, r.status, r.revision, project.id, project.name, project.space_id
		FROM cross_space_record_links l
		JOIN cross_space_relations definition ON (definition.tenant_id, definition.id) = (l.tenant_id, l.relation_id)
		CROSS JOIN LATERAL (SELECT l.source_project_id = $3 AS outbound) opposite
		CROSS JOIN LATERAL (SELECT
			CASE WHEN opposite.outbound THEN l.target_project_id ELSE l.source_project_id END AS project_id,
			CASE WHEN opposite.outbound THEN l.target_type_id ELSE l.source_type_id END AS type_id,
			CASE WHEN opposite.outbound THEN l.target_record_id ELSE l.source_record_id END AS id
		) endpoint
		JOIN accessible_projects project ON project.id = endpoint.project_id
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, project.id, endpoint.type_id, endpoint.id)
		JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision) =
			(r.tenant_id, r.project_id, COALESCE(r.flow_config_revision, r.config_revision))
		WHERE l.tenant_id = $1 AND l.id COLLATE "C" > $5 AND definition.state = 'active'
		AND ((l.source_project_id,l.source_record_id) = ($3,$4) OR (l.target_project_id,l.target_record_id) = ($3,$4))
		AND r.archived_at IS NULL
		AND (CASE WHEN opposite.outbound THEN definition.source_template_id ELSE definition.target_template_id END) IS NOT DISTINCT FROM NULLIF($6, '')
		AND (CASE WHEN opposite.outbound THEN definition.source_project_id ELSE definition.target_project_id END) IS NOT DISTINCT FROM NULLIF($9, '')
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END) = 0
			OR $7 = ANY(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END))
		AND cross_space_definition_matches_pin(
			CASE WHEN opposite.outbound THEN definition.target_project_id ELSE definition.source_project_id END,
			CASE WHEN opposite.outbound THEN definition.target_template_id ELSE definition.source_template_id END,
			config.project_id, config.definition_project_revision, config.definition_template_id, config.space_release_revision)
		AND (config.definition_project_revision IS NULL OR
			cross_space_project_definition_revision(l.tenant_id, project.space_id, project.id) IS NOT NULL)
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END) = 0
			OR r.flow_key = ANY(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END))
		AND `+recordVisibilitySQL("r", member, "project.admin")+`
		ORDER BY l.id COLLATE "C" LIMIT $8`, actor.TenantID, identity, anchor.ProjectID, anchor.ID, afterID,
		anchor.templateID, anchor.flowKey, limit, anchor.definitionProjectID)
}

func crossSpaceLinkOptions(ctx context.Context, tx *sql.Tx, actor Principal, anchor crossSpaceLinkRecord) ([]CrossSpaceRelation, error) {
	return crossSpaceLinkOptionsForAccess(ctx, tx, actor, anchor, false)
}

func crossSpaceLinkOptionsForAccess(ctx context.Context, tx *sql.Tx, actor Principal, anchor crossSpaceLinkRecord, requireEditor bool) ([]CrossSpaceRelation, error) {
	if !anchor.hasDefinitionSource() {
		return []CrossSpaceRelation{}, nil
	}
	projects, identity, member := crossSpaceAccessibleProjects(actor)
	return queryRows(ctx, tx, scanCrossSpaceRelation, `WITH `+projects+` SELECT `+crossSpaceRelationColumns+`
		FROM cross_space_relations relation
		WHERE tenant_id = $1 AND state = 'active'
		AND ((source_space_id,source_type_id) = ($3,$4) OR (target_space_id,target_type_id) = ($3,$4))
		AND (CASE WHEN source_space_id = $3 THEN source_template_id ELSE target_template_id END) IS NOT DISTINCT FROM NULLIF($5,'')
		AND (CASE WHEN source_space_id = $3 THEN source_project_id ELSE target_project_id END) IS NOT DISTINCT FROM NULLIF($9,'')
		AND (cardinality(CASE WHEN source_space_id = $3 THEN source_workflow_ids ELSE target_workflow_ids END) = 0
			OR $6 = ANY(CASE WHEN source_space_id = $3 THEN source_workflow_ids ELSE target_workflow_ids END))
		AND EXISTS (SELECT 1 FROM accessible_projects project
			JOIN entity_types kind ON (kind.tenant_id,kind.project_id) = (relation.tenant_id, project.id)
			JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision) =
				(kind.tenant_id,kind.project_id,project.current_config_revision)
			WHERE project.space_id = CASE WHEN relation.source_space_id = $3 THEN relation.target_space_id ELSE relation.source_space_id END
			AND (NOT $8::boolean OR project.editor)
			AND kind.id = CASE WHEN relation.source_space_id = $3 THEN relation.target_type_id ELSE relation.source_type_id END
			AND ($7 = false OR kind.visibility = 'project')
			AND (project.admin OR cardinality(kind.read_group_ids) = 0 OR `+
		activePermissionGroupSQL("kind.tenant_id", "kind.project_id", member, "kind.read_group_ids")+`)
			AND (cross_space_definition_matches_pin(
					CASE WHEN relation.source_space_id = $3 THEN relation.target_project_id ELSE relation.source_project_id END,
					CASE WHEN relation.source_space_id = $3 THEN relation.target_template_id ELSE relation.source_template_id END,
					config.project_id, config.definition_project_revision, config.definition_template_id, config.space_release_revision)
				OR EXISTS (SELECT 1 FROM records r
					JOIN project_config_revisions pinned ON (pinned.tenant_id,pinned.project_id,pinned.revision) =
						(r.tenant_id,r.project_id,COALESCE(r.flow_config_revision,r.config_revision))
					WHERE (r.tenant_id,r.project_id,r.type_id) = (kind.tenant_id,kind.project_id,kind.id)
					AND r.archived_at IS NULL
					AND cross_space_definition_matches_pin(
						CASE WHEN relation.source_space_id = $3 THEN relation.target_project_id ELSE relation.source_project_id END,
						CASE WHEN relation.source_space_id = $3 THEN relation.target_template_id ELSE relation.source_template_id END,
						pinned.project_id, pinned.definition_project_revision, pinned.definition_template_id, pinned.space_release_revision)
					AND (pinned.definition_project_revision IS NULL OR config.definition_project_revision IS NOT NULL)
					AND (cardinality(CASE WHEN relation.source_space_id = $3 THEN relation.target_workflow_ids ELSE relation.source_workflow_ids END) = 0
						OR r.flow_key = ANY(CASE WHEN relation.source_space_id = $3 THEN relation.target_workflow_ids ELSE relation.source_workflow_ids END))
					AND `+recordVisibilitySQL("r", member, "project.admin")+`)))
		ORDER BY id COLLATE "C"`, actor.TenantID, identity, anchor.SpaceID, anchor.TypeID, anchor.templateID, anchor.flowKey, actor.IsApplication(), requireEditor, anchor.definitionProjectID)
}

func (s *Store) ListCrossSpaceLinkCandidates(ctx context.Context, actor Principal, projectID, recordID string, input CrossSpaceCandidateQueryInput) (CrossSpaceCandidatePage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	input.Search = strings.TrimSpace(input.Search)
	if !configIdentifier.MatchString(input.RelationID) || !validCrossSpaceCandidateText(input.Search) {
		return CrossSpaceCandidatePage{}, invalid("invalid_cross_space_link_query", "请选择有效的跨空间关系和搜索条件")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	defer tx.Rollback()
	anchor, err := readCrossSpaceLinkAnchor(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	options, err := crossSpaceLinkOptions(ctx, tx, actor, anchor)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	index := slices.IndexFunc(options, func(relation CrossSpaceRelation) bool { return relation.ID == input.RelationID })
	if index < 0 {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	relation := options[index]
	var target CrossSpaceRelationEndpoint
	switch {
	case anchor.matches(relation.Source):
		target = relation.Target
	case anchor.matches(relation.Target):
		target = relation.Source
	default:
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	var bindingsRevision int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_cross_space_field_binding_revisions
		WHERE (tenant_id, project_id) = ($1, $2)), 0)`, actor.TenantID, projectID).Scan(&bindingsRevision); err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	scope := crossSpaceCursorScope(actor, projectID, recordID, relation.ID, input.Search,
		strconv.FormatInt(anchor.Revision, 10), strconv.FormatInt(bindingsRevision, 10), strconv.FormatInt(relation.Revision, 10))
	position, err := decodeCrossSpaceCursor(input.Cursor, scope, true)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if anchor.typeDisabled {
		return CrossSpaceCandidatePage{Items: []CrossSpaceRecordEndpoint{}}, tx.Commit()
	}
	page, err := crossSpaceCandidateItems(ctx, tx, actor, anchor, relation.ID, target, input.Search, position, limit, scope, false)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	return page, tx.Commit()
}

func crossSpaceCandidateItems(ctx context.Context, tx *sql.Tx, actor Principal, anchor crossSpaceLinkRecord, relationID string,
	target CrossSpaceRelationEndpoint, search string, position crossSpaceLinkPosition, limit int, scope string, requireEditor bool) (CrossSpaceCandidatePage, error) {
	workflowIDs := target.WorkflowIDs
	if workflowIDs == nil {
		workflowIDs = []string{}
	}
	projects, identity, member := crossSpaceAccessibleProjects(actor)
	anchorPath := crossSpacePathEndpointSQL{
		project: "$12", record: "$18", space: "$20", kind: "$13", template: "$21", definitionProject: "$24",
		workflow: "$22", draft: "NULLIF($23, '')::jsonb", fresh: "$18::uuid IS NULL",
	}
	candidatePath := crossSpacePathEndpointSQL{
		project: "r.project_id", record: "r.id", space: "project.space_id", kind: "r.type_id", template: "config.definition_template_id",
		definitionProject: "CASE WHEN config.definition_project_revision IS NOT NULL THEN config.project_id END",
		workflow:          "r.flow_key", draft: "NULL::jsonb", fresh: "false",
	}
	items, err := queryRows(ctx, tx, scanCrossSpaceLinkCandidate, `WITH `+projects+`, anchor_record AS (
		SELECT CASE WHEN $18::uuid IS NULL THEN NULLIF($19, '')::jsonb ELSE
			(SELECT attributes FROM records WHERE (tenant_id, project_id, id) = ($1, $12, $18)) END AS attributes
	) SELECT
		r.id,r.type_id,r.title,r.status,r.revision,project.id,project.name,project.space_id,
		CASE WHEN $18::uuid IS NULL THEN to_jsonb(ARRAY(
			SELECT DISTINCT dependency.id COLLATE "C" FROM (VALUES
				(anchor_binding.candidate_scope->'sharedPath'->>'sourceRelationId'),
				(peer_binding.candidate_scope->'sharedPath'->>'targetRelationId')
			) AS dependency(id)
			WHERE NULLIF($23, '')::jsonb ? dependency.id ORDER BY 1
		)) ELSE '[]'::jsonb END
		FROM accessible_projects project JOIN records r ON (r.tenant_id,r.project_id) = ($1,project.id)
		CROSS JOIN anchor_record
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = (r.tenant_id,r.project_id,r.type_id)
		JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision) =
			(r.tenant_id, r.project_id, COALESCE(r.flow_config_revision, r.config_revision))
		LEFT JOIN project_cross_space_field_bindings anchor_binding ON (anchor_binding.tenant_id, anchor_binding.project_id,
			anchor_binding.type_id, anchor_binding.relation_id) = ($1, $12, $13, $14)
		LEFT JOIN project_cross_space_field_bindings peer_binding ON (peer_binding.tenant_id, peer_binding.project_id,
			peer_binding.type_id, peer_binding.relation_id) = (r.tenant_id, r.project_id, r.type_id, $14)
		WHERE project.space_id = $3 AND r.type_id = $4 AND r.archived_at IS NULL AND NOT kind.disabled
		AND (NOT $11::boolean OR project.editor)
		AND cross_space_definition_matches_pin(NULLIF($25,''), NULLIF($5,''),
			config.project_id, config.definition_project_revision, config.definition_template_id, config.space_release_revision)
		AND (NULLIF($25,'') IS NULL OR cross_space_project_definition_revision($1, $3, $25) IS NOT NULL)
		AND (cardinality($6::text[]) = 0 OR r.flow_key = ANY($6))
		AND ($7 = '' OR strpos(lower(r.title), lower($7)) > 0)
		AND ($9::uuid IS NULL OR (project.id COLLATE "C",r.id) > ($8,$9))
		AND cross_space_candidate_scope_allows(anchor_binding.candidate_scope, $15, r.status, r.title,
			r.tenant_id, r.project_id, r.type_id, r.attributes, $12, $13, anchor_record.attributes)
		AND cross_space_candidate_scope_allows(peer_binding.candidate_scope, COALESCE(r.business_line_id, ''), $16, $17,
			$1, $12, $13, anchor_record.attributes, r.project_id, r.type_id, r.attributes)
		AND `+crossSpaceSharedPathSQL("anchor_binding.candidate_scope", "$14", "$1", member, "true", anchorPath, candidatePath)+`
		AND `+crossSpaceSharedPathSQL("peer_binding.candidate_scope", "$14", "$1", member, "true", candidatePath, anchorPath)+`
		AND `+recordVisibilitySQL("r", member, "project.admin")+`
		ORDER BY project.id COLLATE "C",r.id LIMIT $10`, actor.TenantID, identity, target.SpaceID,
		target.TypeID, target.TemplateID, workflowIDs, search, position.ProjectID,
		sql.NullString{String: position.ID, Valid: position.ID != ""}, limit+1, requireEditor,
		anchor.ProjectID, anchor.TypeID, relationID, anchor.businessLineID, anchor.Status, anchor.Title,
		sql.NullString{String: anchor.ID, Valid: anchor.ID != ""}, string(anchor.draftValues), anchor.SpaceID, anchor.templateID, anchor.flowKey, string(anchor.draftPathLinks),
		anchor.definitionProjectID, target.ProjectID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	page := CrossSpaceCandidatePage{Items: items[:min(len(items), limit)]}
	if len(items) > limit {
		last := items[limit-1]
		page.NextCursor = encodeCrossSpaceCursor(scope, last.ProjectID, last.ID)
	}
	return page, nil
}
