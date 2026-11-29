package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/google/uuid"
)

type CrossSpaceRecordEndpoint struct {
	RecordLinkEndpoint
	ProjectID             string   `json:"projectId"`
	ProjectName           string   `json:"projectName"`
	SpaceID               string   `json:"spaceId"`
	TypeName              string   `json:"typeName,omitempty"`
	PathSourceRelationIDs []string `json:"pathSourceRelationIds,omitempty"`
	RequiresAdjustment    bool     `json:"requiresAdjustment,omitempty"`
}

type CrossSpaceRecordLink struct {
	ID              string                   `json:"id"`
	RelationID      string                   `json:"relationId"`
	SourceProjectID string                   `json:"sourceProjectId"`
	SourceRecordID  string                   `json:"sourceRecordId"`
	TargetProjectID string                   `json:"targetProjectId"`
	TargetRecordID  string                   `json:"targetRecordId"`
	Direction       string                   `json:"direction"`
	Record          CrossSpaceRecordEndpoint `json:"record"`
}

type CreateCrossSpaceRecordLinkInput struct {
	RelationID      string                      `json:"relationId,omitempty"`
	TargetProjectID string                      `json:"targetProjectId"`
	TargetRecordID  string                      `json:"targetRecordId"`
	Field           *CrossSpaceFieldLinkGuard   `json:"field,omitempty"`
	View            *CrossSpaceRelatedViewGuard `json:"view,omitempty"`
	resolvedView    *crossSpaceResolvedRelatedView
}

type crossSpaceLinkRecord struct {
	CrossSpaceRecordEndpoint
	definitionProjectID string
	templateID          string
	flowKey             string
	businessLineID      string
	draftValues         []byte
	draftPathLinks      []byte
	native              bool
	typeDisabled        bool
}

func (record crossSpaceLinkRecord) hasDefinitionSource() bool {
	return record.native || record.templateID != "" || record.definitionProjectID != ""
}

func (record crossSpaceLinkRecord) matches(endpoint CrossSpaceRelationEndpoint) bool {
	return record.SpaceID == endpoint.SpaceID && record.TypeID == endpoint.TypeID &&
		record.hasDefinitionSource() && record.definitionProjectID == endpoint.ProjectID && record.templateID == endpoint.TemplateID &&
		(len(endpoint.WorkflowIDs) == 0 || slices.Contains(endpoint.WorkflowIDs, record.flowKey))
}

func loadCrossSpaceLinkRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (crossSpaceLinkRecord, error) {
	var row crossSpaceLinkRecord
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.type_id, r.title, r.status, r.revision, p.id, p.name, p.space_id,
		COALESCE(c.definition_template_id, ''), COALESCE(r.flow_key, ''), COALESCE(r.business_line_id, ''),
		c.space_release_revision IS NOT NULL, kind.disabled,
		CASE WHEN c.definition_project_revision IS NOT NULL AND
			cross_space_project_definition_revision(p.tenant_id, p.space_id, p.id) IS NOT NULL THEN c.project_id ELSE '' END
		FROM records r JOIN active_projects p ON (p.tenant_id, p.id) = (r.tenant_id, r.project_id)
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		JOIN project_config_revisions c ON (c.tenant_id, c.project_id, c.revision) =
			(r.tenant_id, r.project_id, COALESCE(r.flow_config_revision, r.config_revision))
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND r.archived_at IS NULL`, tenantID, projectID, recordID).
		Scan(&row.ID, &row.TypeID, &row.Title, &row.Status, &row.Revision, &row.ProjectID, &row.ProjectName,
			&row.SpaceID, &row.templateID, &row.flowKey, &row.businessLineID, &row.native, &row.typeDisabled, &row.definitionProjectID)
	if errors.Is(err, sql.ErrNoRows) {
		return row, invisibleRecord()
	}
	return row, err
}

func crossSpaceLinkUnavailable() error {
	return missing("cross_space_link_not_found", "跨空间关联不存在或无法访问")
}

func maskCrossSpaceLinkMissing(err error) error {
	var domain *Error
	if errors.As(err, &domain) && domain.Status == 404 {
		return crossSpaceLinkUnavailable()
	}
	return err
}

func (s *Store) CreateCrossSpaceRecordLink(ctx context.Context, actor Principal, projectID, recordID string, input CreateCrossSpaceRecordLinkInput) (CrossSpaceRecordLink, error) {
	if !configIdentifier.MatchString(projectID) || !ValidWorkItemID(recordID) ||
		!configIdentifier.MatchString(input.TargetProjectID) ||
		!ValidWorkItemID(input.TargetRecordID) || projectID == input.TargetProjectID {
		return CrossSpaceRecordLink{}, invalid("invalid_cross_space_link", "请选择跨空间关系和目标工作项")
	}
	if input.View != nil {
		if input.RelationID != "" || input.Field != nil {
			return CrossSpaceRecordLink{}, invalid("invalid_cross_space_link", "关联视图、直接关系和字段保护条件须择一提交")
		}
		if err := input.View.Validate(); err != nil {
			return CrossSpaceRecordLink{}, err
		}
	} else if !configIdentifier.MatchString(input.RelationID) {
		return CrossSpaceRecordLink{}, invalid("invalid_cross_space_link", "请选择跨空间关系和目标工作项")
	}
	if input.Field != nil {
		if err := validateCrossSpaceFieldLinkGuard(*input.Field); err != nil {
			return CrossSpaceRecordLink{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CrossSpaceRecordLink{}, err
	}
	defer tx.Rollback()
	if err := lockCrossSpaceLinkProjects(ctx, tx, actor, projectID, input.TargetProjectID); err != nil {
		return CrossSpaceRecordLink{}, err
	}
	if input.View != nil {
		view, err := resolveCrossSpaceLinkWriteView(ctx, tx, actor, projectID, recordID, *input.View)
		if err != nil {
			return CrossSpaceRecordLink{}, err
		}
		input.RelationID = view.selection.relationID
		input.resolvedView = &view
	}
	link, err := createCrossSpaceRecordLinkInTransaction(ctx, tx, actor, projectID, recordID, input, nil)
	if err != nil {
		return CrossSpaceRecordLink{}, err
	}
	if input.View != nil {
		targets := []RelatedViewAttachTarget{{ProjectID: input.TargetProjectID, RecordID: input.TargetRecordID}}
		if err := requireCrossSpaceRelatedViewWriteFilter(ctx, tx, actor, projectID, recordID, input.View.ViewID, targets); err != nil {
			return CrossSpaceRecordLink{}, err
		}
	}
	return link, tx.Commit()
}

func createCrossSpaceRecordLinkInTransaction(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string, input CreateCrossSpaceRecordLinkInput, deferredPaths *[]crossSpacePathCheck) (CrossSpaceRecordLink, error) {
	freshAnchor := deferredPaths != nil
	anchor, err := writableCrossSpaceLinkRecord(ctx, tx, actor, projectID, recordID, freshAnchor)
	if err != nil {
		return CrossSpaceRecordLink{}, err
	}
	counterpart, err := writableCrossSpaceLinkRecord(ctx, tx, actor, input.TargetProjectID, input.TargetRecordID, false)
	if err != nil {
		return CrossSpaceRecordLink{}, err
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, input.RelationID, true)
	if err != nil {
		return CrossSpaceRecordLink{}, maskCrossSpaceLinkMissing(err)
	}
	if input.View != nil && relation.Revision != input.View.ExpectedRelationRevision {
		return CrossSpaceRecordLink{}, staleCrossSpaceViewRelation()
	}
	if input.Field != nil {
		if err := checkCrossSpaceFieldLinkGuard(ctx, tx, actor, anchor, relation.ID, *input.Field); err != nil {
			return CrossSpaceRecordLink{}, err
		}
	}
	if relation.State != crossSpaceRelationActive {
		return CrossSpaceRecordLink{}, crossSpaceLinkUnavailable()
	}
	source, target, direction, err := resolveCrossSpaceLinkEndpoints(anchor, counterpart, relation)
	if err != nil {
		return CrossSpaceRecordLink{}, err
	}
	if view := input.resolvedView; view != nil {
		if !counterpart.matches(view.peer) {
			return CrossSpaceRecordLink{}, crossSpaceLinkUnavailable()
		}
		if filter := view.source.CrossSpaceFilter; filter != nil {
			access, err := loadRecordWriteAccess(ctx, tx, actor, counterpart.ProjectID)
			if err != nil {
				return CrossSpaceRecordLink{}, err
			}
			if err := requireCrossSpaceRelatedViewFilterMatch(ctx, access, filter, counterpart.ID); err != nil {
				return CrossSpaceRecordLink{}, err
			}
		}
	}
	link := CrossSpaceRecordLink{
		RelationID: relation.ID, SourceProjectID: source.ProjectID, SourceRecordID: source.ID,
		TargetProjectID: target.ProjectID, TargetRecordID: target.ID, Direction: direction, Record: counterpart.CrossSpaceRecordEndpoint,
	}
	var sourceCount, targetCount int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT id FROM cross_space_record_links
		WHERE tenant_id = $1 AND relation_id = $2 AND source_project_id = $3 AND source_record_id = $4
		AND target_project_id = $5 AND target_record_id = $6), ''),
		(SELECT count(*) FROM cross_space_record_links WHERE tenant_id = $1 AND relation_id = $2
			AND source_project_id = $3 AND source_record_id = $4),
		(SELECT count(*) FROM cross_space_record_links WHERE tenant_id = $1 AND relation_id = $2
			AND target_project_id = $5 AND target_record_id = $6)`,
		actor.TenantID, relation.ID, source.ProjectID, source.ID, target.ProjectID, target.ID).
		Scan(&link.ID, &sourceCount, &targetCount); err != nil {
		return CrossSpaceRecordLink{}, err
	}
	if link.ID != "" {
		return link, nil
	}
	// Both project locks are held. Use the currently adopted type flags for new
	// edges while retaining the existing edge and its retry behavior.
	if source.typeDisabled || target.typeDisabled {
		return CrossSpaceRecordLink{}, crossSpaceLinkUnavailable()
	}
	if err := requireCrossSpaceCandidateScopes(ctx, tx, actor.TenantID, relation.ID, source, target, false); err != nil {
		return CrossSpaceRecordLink{}, err
	}
	pathCheck := crossSpacePathCheck{relationID: relation.ID, source: source, target: target}
	if !freshAnchor {
		if err := pathCheck.require(ctx, tx, actor); err != nil {
			return CrossSpaceRecordLink{}, err
		}
	}
	if (relation.SourceMax != nil && sourceCount >= *relation.SourceMax) ||
		(relation.TargetMax != nil && targetCount >= *relation.TargetMax) {
		if !freshAnchor {
			return CrossSpaceRecordLink{}, crossSpaceLinkLimit()
		}
		hasPath, err := pathCheck.hasScope(ctx, tx, actor.TenantID)
		if err != nil {
			return CrossSpaceRecordLink{}, err
		}
		if !hasPath {
			return CrossSpaceRecordLink{}, crossSpaceLinkLimit()
		}
		pathCheck.overCapacity = true
	}
	if freshAnchor {
		pathCheck.freshProjectID = projectID
		*deferredPaths = append(*deferredPaths, pathCheck)
		if pathCheck.overCapacity {
			// Check proof alongside the other draft fields before exposing capacity.
			return link, nil
		}
	}
	link.ID = uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO cross_space_record_links
		(tenant_id,id,relation_id,source_space_id,source_project_id,source_type_id,source_record_id,
		 target_space_id,target_project_id,target_type_id,target_record_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		actor.TenantID, link.ID, relation.ID, source.SpaceID, source.ProjectID, source.TypeID, source.ID,
		target.SpaceID, target.ProjectID, target.TypeID, target.ID); err != nil {
		return CrossSpaceRecordLink{}, err
	}
	if err := appendCrossSpaceLinkEvent(ctx, tx, actor, "work_item.cross_space_linked", link); err != nil {
		return CrossSpaceRecordLink{}, err
	}
	return link, nil
}

func resolveCrossSpaceLinkEndpoints(anchor, counterpart crossSpaceLinkRecord, relation CrossSpaceRelation) (source, target crossSpaceLinkRecord, direction string, err error) {
	switch {
	case anchor.matches(relation.Source):
		source, target, direction = anchor, counterpart, recordLinkOutbound
	case anchor.matches(relation.Target):
		source, target, direction = counterpart, anchor, recordLinkInbound
	default:
		return source, target, "", crossSpaceLinkUnavailable()
	}
	if !source.matches(relation.Source) || !target.matches(relation.Target) {
		return source, target, "", invalid("invalid_cross_space_link_endpoint", "工作项类型、定义来源或流程不符合跨空间关系")
	}
	return source, target, direction, nil
}

func crossSpaceLinkLimit() error {
	return conflict("relation_limit", "此关系的关联数量已达到上限")
}

func requireCrossSpaceCandidateScopes(ctx context.Context, tx *sql.Tx, tenantID, relationID string, source, target crossSpaceLinkRecord, draftWitness bool) error {
	allowed, err := crossSpaceCandidateScopesMatch(ctx, tx, tenantID, relationID, source, target, draftWitness, "", nil)
	if err == nil && !allowed {
		return crossSpaceLinkUnavailable()
	}
	return err
}

func crossSpaceCandidateScopesMatch(ctx context.Context, tx *sql.Tx, tenantID, relationID string, source, target crossSpaceLinkRecord,
	draftWitness bool, prospectiveProject string, patch []byte) (bool, error) {
	// Only the selected peer project's work item is changed in this prospective
	// evaluation. Its attributes are inputs to the bindings on both endpoints.
	attributes := relatedViewProspectiveAttributesSQL("attributes", "NULLIF($18, '')::jsonb")
	var allowed bool
	err := tx.QueryRowContext(ctx, `WITH source_record AS (
		SELECT CASE WHEN $14::uuid IS NULL THEN NULLIF($15, '')::jsonb ELSE
			(SELECT CASE WHEN $17::text = $3 THEN `+attributes+` ELSE attributes END
			FROM records WHERE (tenant_id, project_id, id) = ($1, $3, $14)) END AS attributes
	), target_record AS (
		SELECT CASE WHEN $17::text = $5 THEN `+attributes+` ELSE attributes END AS attributes
		FROM records WHERE (tenant_id, project_id, id) = ($1, $5, $13)
	) SELECT NOT EXISTS (
		SELECT 1 FROM project_cross_space_field_bindings b
		WHERE b.tenant_id = $1 AND b.relation_id = $2 AND b.candidate_scope IS NOT NULL
		AND ((b.project_id, b.type_id) = ($3, $4) OR (b.project_id, b.type_id) = ($5, $6))
		AND (($16::boolean AND b.candidate_scope ? 'sharedPath') OR NOT CASE WHEN b.project_id = $3
			THEN cross_space_candidate_scope_allows(b.candidate_scope, $7, $8, $9, $1, $5, $6,
				(SELECT attributes FROM target_record), $3, $4, (SELECT attributes FROM source_record))
			ELSE cross_space_candidate_scope_allows(b.candidate_scope, $10, $11, $12, $1, $3, $4,
				(SELECT attributes FROM source_record), $5, $6, (SELECT attributes FROM target_record)) END))`,
		tenantID, relationID, source.ProjectID, source.TypeID, target.ProjectID, target.TypeID,
		source.businessLineID, target.Status, target.Title, target.businessLineID, source.Status, source.Title,
		target.ID, sql.NullString{String: source.ID, Valid: source.ID != ""}, string(source.draftValues), draftWitness, prospectiveProject, string(patch)).Scan(&allowed)
	return allowed, err
}

func (s *Store) DeleteCrossSpaceRecordLink(ctx context.Context, actor Principal, projectID, recordID, linkID string) error {
	return s.deleteCrossSpaceRecordLink(ctx, actor, projectID, recordID, linkID, nil)
}

func (s *Store) DeleteCrossSpaceFieldRecordLink(ctx context.Context, actor Principal, projectID, recordID, linkID string, field CrossSpaceFieldLinkGuard) error {
	if err := validateCrossSpaceFieldLinkGuard(field); err != nil {
		return err
	}
	return s.deleteCrossSpaceRecordLink(ctx, actor, projectID, recordID, linkID, &field)
}

func (s *Store) deleteCrossSpaceRecordLink(ctx context.Context, actor Principal, projectID, recordID, linkID string, field *CrossSpaceFieldLinkGuard) error {
	if !configIdentifier.MatchString(projectID) || !ValidWorkItemID(recordID) || !configIdentifier.MatchString(linkID) {
		return invalid("invalid_cross_space_link", "跨空间关联或工作项标识无效")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if actor.automation != nil {
		return applicationOperationForbidden()
	}
	if _, err := projectRevisionForScope(ctx, tx, actor, projectID, ApplicationScopeWorkItemsWrite, false); err != nil {
		return err
	}
	var link CrossSpaceRecordLink
	link.ID = linkID
	err = tx.QueryRowContext(ctx, `SELECT link.relation_id, link.source_project_id, link.source_record_id, link.target_project_id, link.target_record_id
		FROM cross_space_record_links link
		JOIN cross_space_relations relation ON (relation.tenant_id,relation.id) = (link.tenant_id,link.relation_id)
		WHERE link.tenant_id = $1 AND link.id = $2 AND relation.state = 'active'
		AND ((link.source_project_id, link.source_record_id) = ($3,$4) OR (link.target_project_id, link.target_record_id) = ($3,$4))`,
		actor.TenantID, linkID, projectID, recordID).
		Scan(&link.RelationID, &link.SourceProjectID, &link.SourceRecordID, &link.TargetProjectID, &link.TargetRecordID)
	if errors.Is(err, sql.ErrNoRows) {
		return crossSpaceLinkUnavailable()
	}
	if err != nil {
		return err
	}
	for _, endpoint := range [][2]string{{link.SourceProjectID, link.SourceRecordID}, {link.TargetProjectID, link.TargetRecordID}} {
		access, err := loadRecordAccess(ctx, tx, actor, endpoint[0])
		if err != nil {
			return maskCrossSpaceLinkMissing(err)
		}
		if err := access.requireRecordVisibility(ctx, endpoint[1], true); err != nil {
			return maskCrossSpaceLinkMissing(err)
		}
	}
	if err := lockCrossSpaceLinkProjects(ctx, tx, actor, link.SourceProjectID, link.TargetProjectID); err != nil {
		return maskCrossSpaceLinkMissing(err)
	}
	source, err := writableCrossSpaceLinkRecord(ctx, tx, actor, link.SourceProjectID, link.SourceRecordID, false)
	if err != nil {
		return maskCrossSpaceLinkMissing(err)
	}
	target, err := writableCrossSpaceLinkRecord(ctx, tx, actor, link.TargetProjectID, link.TargetRecordID, false)
	if err != nil {
		return maskCrossSpaceLinkMissing(err)
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, link.RelationID, true)
	if err != nil {
		return maskCrossSpaceLinkMissing(err)
	}
	if field != nil {
		anchor := source
		if anchor.ProjectID != projectID {
			anchor = target
		}
		if err := checkCrossSpaceFieldLinkGuard(ctx, tx, actor, anchor, relation.ID, *field); err != nil {
			return err
		}
	}
	if relation.State != crossSpaceRelationActive || !source.matches(relation.Source) || !target.matches(relation.Target) {
		return crossSpaceLinkUnavailable()
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM cross_space_record_links WHERE tenant_id = $1 AND id = $2`, actor.TenantID, link.ID)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows == 0 {
		return err
	}
	if err := appendCrossSpaceLinkEvent(ctx, tx, actor, "work_item.cross_space_unlinked", link); err != nil {
		return err
	}
	return tx.Commit()
}

func lockCrossSpaceLinkProjects(ctx context.Context, tx *sql.Tx, actor Principal, projects ...string) error {
	_, err := lockCrossSpaceLinkWriteProjects(ctx, tx, actor, projects)
	return err
}

func lockCrossSpaceLinkWriteProjects(ctx context.Context, tx *sql.Tx, actor Principal, projects []string) (map[string]int64, error) {
	revisions, err := lockCrossProjectWriteProjects(ctx, tx, actor, projects)
	var domain *Error
	if actor.IsApplication() && errors.As(err, &domain) && domain.Code == "project_not_found" {
		return nil, crossSpaceLinkUnavailable()
	}
	return revisions, err
}

func lockCrossProjectWriteProjects(ctx context.Context, tx *sql.Tx, actor Principal, projects []string) (map[string]int64, error) {
	if actor.automation != nil {
		return nil, applicationOperationForbidden()
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return nil, err
	}
	projectIDs := slices.Clone(projects)
	slices.Sort(projectIDs)
	if actor.IsApplication() {
		// Acquire every project lock before scope checks can lock the installation.
		ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT p.id FROM projects p JOIN application_project_grants g
			ON (g.tenant_id,g.project_id) = (p.tenant_id,p.id)
			WHERE p.tenant_id = $1 AND p.id = ANY($2::text[]) AND g.installation_id = $3 AND project_scope_is_active(p.tenant_id,p.id)
			ORDER BY p.id COLLATE "C" FOR UPDATE OF p`, actor.TenantID, projectIDs, actor.InstallationID)
		if err != nil {
			return nil, err
		}
		if len(ids) != len(projectIDs) {
			return nil, missing("project_not_found", "项目不存在或无法访问")
		}
	}
	revisions := make(map[string]int64, len(projectIDs))
	for _, id := range projectIDs {
		revision, err := projectRevisionForScope(ctx, tx, actor, id, ApplicationScopeWorkItemsWrite, true)
		if err != nil {
			return nil, err
		}
		if revision == 0 {
			return nil, conflict("project_unpublished", "项目配置尚未发布")
		}
		revisions[id] = revision
	}
	return revisions, nil
}

func writableCrossSpaceLinkRecord(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string, fresh bool) (crossSpaceLinkRecord, error) {
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return crossSpaceLinkRecord{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return crossSpaceLinkRecord{}, err
	}
	// Initial field values belong to the already authorized creation command.
	// Only its newly inserted anchor can bypass the ordinary update policy.
	if !fresh {
		if err := requireCrossSpaceLinkRecordUpdate(ctx, access, recordID); err != nil {
			return crossSpaceLinkRecord{}, err
		}
	}
	return loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID, projectID, recordID)
}

func requireCrossSpaceLinkRecordUpdate(ctx context.Context, access recordAccess, recordID string) error {
	policy, err := access.loadRecordActionAccess(ctx, recordID)
	if err != nil || policy.policy.Update == nil {
		return err
	}
	record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return err
	}
	return policy.require(ctx, access, record, policy.policy.Update, access.writing)
}

func appendCrossSpaceLinkEvent(ctx context.Context, tx *sql.Tx, actor Principal, eventType string, link CrossSpaceRecordLink) error {
	data := crossSpaceLinkEvent{link.RelationID, link.SourceProjectID, link.SourceRecordID, link.TargetProjectID, link.TargetRecordID}
	resource := eventResource{Type: "cross_space_link", ID: link.ID}
	for _, id := range []string{link.SourceProjectID, link.TargetProjectID} {
		if err := appendEvent(ctx, tx, actor, id, eventType, resource, data); err != nil {
			return err
		}
	}
	return nil
}
