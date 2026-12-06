package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ones.local/backend/internal/crossspacekit"
)

type CrossSpaceRecordEndpoint = crossspacekit.CrossSpaceRecordEndpoint

type CrossSpaceRecordLink = crossspacekit.CrossSpaceRecordLink

type CreateCrossSpaceRecordLinkInput = crossspacekit.CreateCrossSpaceRecordLinkInput

type crossSpaceLinkRecord struct {
	CrossSpaceRecordEndpoint
	flowKey        string
	businessLineID string
	draftValues    []byte
	draftPathLinks []byte
	typeDisabled   bool
}

func (record crossSpaceLinkRecord) matches(endpoint CrossSpaceRelationEndpoint) bool {
	return record.SpaceID == endpoint.SpaceID && record.ProjectID == endpoint.ProjectID && record.TypeID == endpoint.TypeID &&
		(len(endpoint.WorkflowIDs) == 0 || slices.Contains(endpoint.WorkflowIDs, record.flowKey))
}

func loadCrossSpaceLinkRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (crossSpaceLinkRecord, error) {
	var row crossSpaceLinkRecord
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.type_id, r.title, r.status, r.revision, p.id, p.name, p.space_id,
		COALESCE(r.flow_key, ''), COALESCE(r.business_line_id, ''), kind.disabled
		FROM records r JOIN active_projects p ON (p.tenant_id, p.id) = (r.tenant_id, r.project_id)
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND r.archived_at IS NULL`, tenantID, projectID, recordID).
		Scan(&row.ID, &row.TypeID, &row.Title, &row.Status, &row.Revision, &row.ProjectID, &row.ProjectName,
			&row.SpaceID, &row.flowKey, &row.businessLineID, &row.typeDisabled)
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
	if automationExecutionForActor(ctx, actor) != nil {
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

func (s *Store) CreateCrossSpaceRecordLink(ctx context.Context, actor Principal, projectID, recordID string, input CreateCrossSpaceRecordLinkInput) (CrossSpaceRecordLink, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceRecordLink{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), projectID, recordID, input)
}

func (s *Store) DeleteCrossSpaceRecordLink(ctx context.Context, actor Principal, projectID, recordID, linkID string) error {
	if s.crossSpaceConfiguration == nil {
		return errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(actor), projectID, recordID, linkID)
}

func (s *Store) DeleteCrossSpaceFieldRecordLink(ctx context.Context, actor Principal, projectID, recordID, linkID string, field CrossSpaceFieldLinkGuard) error {
	if s.crossSpaceConfiguration == nil {
		return errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.DeleteCrossSpaceFieldRecordLink(ctx, crossSpaceActor(actor), projectID, recordID, linkID, field)
}
