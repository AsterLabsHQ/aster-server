package crossspace

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/google/uuid"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

type (
	RelatedViewAttachPreviewItem = crossspacemodel.RelatedViewAttachPreviewItem
	linkRecord                   = crossspacemodel.LinkRecord
)

func maskCrossSpaceLinkMissing(err error) error {
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Status == 404 {
		return crossSpaceLinkUnavailable()
	}
	return err
}

func (s *Service) CreateCrossSpaceRecordLink(ctx context.Context, actor actor, projectID, recordID string, input crossspacebiz.CreateCrossSpaceRecordLinkInput) (crossspacebiz.CrossSpaceRecordLink, error) {
	if !crossspacemodel.ValidIdentifier(projectID) || !platformid.IsValidUUIDv7(recordID) ||
		!crossspacemodel.ValidIdentifier(input.TargetProjectID) ||
		!platformid.IsValidUUIDv7(input.TargetRecordID) || projectID == input.TargetProjectID {
		return crossspacebiz.CrossSpaceRecordLink{}, invalid("invalid_cross_space_link", "请选择跨空间关系和目标工作项")
	}
	if input.View != nil {
		if input.RelationID != "" || input.Field != nil {
			return crossspacebiz.CrossSpaceRecordLink{}, invalid("invalid_cross_space_link", "关联视图、直接关系和字段保护条件须择一提交")
		}
		if err := input.View.Validate(); err != nil {
			return crossspacebiz.CrossSpaceRecordLink{}, err
		}
	} else if !crossspacemodel.ValidIdentifier(input.RelationID) {
		return crossspacebiz.CrossSpaceRecordLink{}, invalid("invalid_cross_space_link", "请选择跨空间关系和目标工作项")
	}
	if input.Field != nil {
		if err := input.Field.Validate(); err != nil {
			return crossspacebiz.CrossSpaceRecordLink{}, err
		}
	}
	ctx = s.transactionContext(ctx)
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	if err := s.lockCrossSpaceLinkProjects(ctx, tx, actor, projectID, input.TargetProjectID); err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	var view *crossspacemodel.LinkView
	if input.View != nil {
		resolved, err := s.collaborators.LinkWrite.ResolveWriteView(ctx, tx, actor, projectID, recordID, *input.View)
		if err != nil {
			return crossspacebiz.CrossSpaceRecordLink{}, err
		}
		input.RelationID = resolved.Relation.ID
		view = &resolved
	}
	link, err := s.createCrossSpaceRecordLinkInTransaction(ctx, tx, actor, projectID, recordID, input, view, nil)
	if err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	if input.View != nil {
		targets := []crossspacebiz.RelatedViewAttachTarget{{ProjectID: input.TargetProjectID, RecordID: input.TargetRecordID}}
		if err := s.collaborators.LinkWrite.RequireViewWriteFilter(ctx, tx, actor, projectID, recordID, input.View.ViewID, targets); err != nil {
			return crossspacebiz.CrossSpaceRecordLink{}, err
		}
	}
	return link, transaction.Commit()
}

func (s *Service) createCrossSpaceRecordLinkInTransaction(ctx context.Context, tx *sql.Tx, actor actor, projectID, recordID string, input crossspacebiz.CreateCrossSpaceRecordLinkInput, view *crossspacemodel.LinkView, deferredPaths *[]crossSpacePathCheck) (crossspacebiz.CrossSpaceRecordLink, error) {
	freshAnchor := deferredPaths != nil
	anchor, err := s.collaborators.LinkWrite.LoadWritableWorkItem(ctx, tx, actor, projectID, recordID, freshAnchor)
	if err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	counterpart, err := s.collaborators.LinkWrite.LoadWritableWorkItem(ctx, tx, actor, input.TargetProjectID, input.TargetRecordID, false)
	if err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, input.RelationID, true)
	if err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, maskCrossSpaceLinkMissing(err)
	}
	if input.View != nil && relation.Revision != input.View.ExpectedRelationRevision {
		return crossspacebiz.CrossSpaceRecordLink{}, staleCrossSpaceViewRelation()
	}
	if input.Field != nil {
		if err := s.checkCrossSpaceFieldLinkGuard(ctx, tx, actor, anchor, relation.ID, *input.Field); err != nil {
			return crossspacebiz.CrossSpaceRecordLink{}, err
		}
	}
	if relation.State != crossSpaceRelationActive {
		return crossspacebiz.CrossSpaceRecordLink{}, crossSpaceLinkUnavailable()
	}
	source, target, direction, err := resolveCrossSpaceLinkEndpoints(anchor, counterpart, relation)
	if err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	if view != nil {
		if !counterpart.Matches(view.Peer) {
			return crossspacebiz.CrossSpaceRecordLink{}, crossSpaceLinkUnavailable()
		}
		if filter := view.Filter; filter != nil {
			if err := s.collaborators.LinkWrite.RequireWorkItemFilter(ctx, tx, actor, counterpart.ProjectID, counterpart.ID, filter); err != nil {
				return crossspacebiz.CrossSpaceRecordLink{}, err
			}
		}
	}
	link := crossspacebiz.CrossSpaceRecordLink{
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
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	if link.ID != "" {
		return link, nil
	}
	// Both project locks are held. Use the currently adopted type flags for new
	// edges while retaining the existing edge and its retry behavior.
	if source.TypeDisabled || target.TypeDisabled {
		return crossspacebiz.CrossSpaceRecordLink{}, crossSpaceLinkUnavailable()
	}
	if err := requireCrossSpaceCandidateScopes(ctx, tx, actor.TenantID, relation.ID, source, target, false); err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	pathCheck := crossSpacePathCheck{relationID: relation.ID, source: source, target: target}
	if !freshAnchor {
		if err := s.requireCrossSpacePath(ctx, tx, actor, pathCheck); err != nil {
			return crossspacebiz.CrossSpaceRecordLink{}, err
		}
	}
	if (relation.SourceMax != nil && sourceCount >= *relation.SourceMax) ||
		(relation.TargetMax != nil && targetCount >= *relation.TargetMax) {
		if !freshAnchor {
			return crossspacebiz.CrossSpaceRecordLink{}, crossSpaceLinkLimit()
		}
		hasPath, err := pathCheck.hasScope(ctx, tx, actor.TenantID)
		if err != nil {
			return crossspacebiz.CrossSpaceRecordLink{}, err
		}
		if !hasPath {
			return crossspacebiz.CrossSpaceRecordLink{}, crossSpaceLinkLimit()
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
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	if err := s.appendCrossSpaceLinkEvent(ctx, tx, actor, "work_item.cross_space_linked", link, relation, source, target); err != nil {
		return crossspacebiz.CrossSpaceRecordLink{}, err
	}
	return link, nil
}

func resolveCrossSpaceLinkEndpoints(anchor, counterpart linkRecord, relation crossspacebiz.CrossSpaceRelation) (source, target linkRecord, direction string, err error) {
	switch {
	case anchor.Matches(relation.Source):
		source, target, direction = anchor, counterpart, crossspacemodel.LinkOutbound
	case anchor.Matches(relation.Target):
		source, target, direction = counterpart, anchor, crossspacemodel.LinkInbound
	default:
		return source, target, "", crossSpaceLinkUnavailable()
	}
	if !source.Matches(relation.Source) || !target.Matches(relation.Target) {
		return source, target, "", invalid("invalid_cross_space_link_endpoint", "工作项类型、定义来源或流程不符合跨空间关系")
	}
	return source, target, direction, nil
}

func crossSpaceLinkLimit() error {
	return conflict("relation_limit", "此关系的关联数量已达到上限")
}

func requireCrossSpaceCandidateScopes(ctx context.Context, tx *sql.Tx, tenantID, relationID string, source, target linkRecord, draftWitness bool) error {
	allowed, err := CandidateScopesMatchTx(ctx, tx, tenantID, relationID, source, target, draftWitness, "", nil)
	if err == nil && !allowed {
		return crossSpaceLinkUnavailable()
	}
	return err
}

// CandidateScopesMatchTx checks the relation's field-binding policies in the caller's transaction.
func CandidateScopesMatchTx(ctx context.Context, tx *sql.Tx, tenantID, relationID string, source, target crossspacemodel.LinkRecord,
	draftWitness bool, prospectiveProject string, patch []byte) (bool, error) {
	// Only the selected peer project's work item is changed in this prospective
	// evaluation. Its attributes are inputs to the bindings on both endpoints.
	const attributes = `(attributes - ARRAY(SELECT key FROM jsonb_each(NULLIF($18, '')::jsonb) WHERE value = 'null'::jsonb)) ||
			COALESCE((SELECT jsonb_object_agg(key, value) FROM jsonb_each(NULLIF($18, '')::jsonb) WHERE value <> 'null'::jsonb), '{}'::jsonb)`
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
		WHERE b.tenant_id = $1 AND b.relation_id = $2 AND b.candidate_scope <> '{}'::jsonb
		AND ((b.project_id, b.type_id) = ($3, $4) OR (b.project_id, b.type_id) = ($5, $6))
		AND (($16::boolean AND b.candidate_scope ? 'sharedPath') OR NOT CASE WHEN b.project_id = $3
			THEN cross_space_candidate_scope_allows(b.candidate_scope, $7, $8, $9, $1, $5, $6,
				(SELECT attributes FROM target_record), $3, $4, (SELECT attributes FROM source_record))
			ELSE cross_space_candidate_scope_allows(b.candidate_scope, $10, $11, $12, $1, $3, $4,
				(SELECT attributes FROM source_record), $5, $6, (SELECT attributes FROM target_record)) END))`,
		tenantID, relationID, source.ProjectID, source.TypeID, target.ProjectID, target.TypeID,
		source.BusinessLineID, target.Status, target.Title, target.BusinessLineID, source.Status, source.Title,
		target.ID, sql.NullString{String: source.ID, Valid: source.ID != ""}, string(source.DraftValues), draftWitness, prospectiveProject, string(patch)).Scan(&allowed)
	return allowed, err
}

func (s *Service) DeleteCrossSpaceRecordLink(ctx context.Context, actor actor, projectID, recordID, linkID string) error {
	return s.deleteCrossSpaceRecordLink(ctx, actor, projectID, recordID, linkID, nil)
}

func (s *Service) DeleteCrossSpaceFieldRecordLink(ctx context.Context, actor actor, projectID, recordID, linkID string, field crossspacebiz.CrossSpaceFieldLinkGuard) error {
	if err := field.Validate(); err != nil {
		return err
	}
	return s.deleteCrossSpaceRecordLink(ctx, actor, projectID, recordID, linkID, &field)
}

func (s *Service) deleteCrossSpaceRecordLink(ctx context.Context, actor actor, projectID, recordID, linkID string, field *crossspacebiz.CrossSpaceFieldLinkGuard) error {
	if !crossspacemodel.ValidIdentifier(projectID) || !platformid.IsValidUUIDv7(recordID) || !crossspacemodel.ValidIdentifier(linkID) {
		return invalid("invalid_cross_space_link", "跨空间关联或工作项标识无效")
	}
	ctx = s.transactionContext(ctx)
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	if linkAutomationExecution(ctx, actor) != nil {
		return errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if err := s.collaborators.LinkWrite.RequireWorkItemWriteScope(ctx, tx, actor, projectID); err != nil {
		return err
	}
	var link crossspacebiz.CrossSpaceRecordLink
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
		if err := s.collaborators.LinkWrite.RequireVisibleWorkItem(ctx, tx, actor, endpoint[0], endpoint[1]); err != nil {
			return maskCrossSpaceLinkMissing(err)
		}
	}
	if err := s.lockCrossSpaceLinkProjects(ctx, tx, actor, link.SourceProjectID, link.TargetProjectID); err != nil {
		return maskCrossSpaceLinkMissing(err)
	}
	source, err := s.collaborators.LinkWrite.LoadWritableWorkItem(ctx, tx, actor, link.SourceProjectID, link.SourceRecordID, false)
	if err != nil {
		return maskCrossSpaceLinkMissing(err)
	}
	target, err := s.collaborators.LinkWrite.LoadWritableWorkItem(ctx, tx, actor, link.TargetProjectID, link.TargetRecordID, false)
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
		if err := s.checkCrossSpaceFieldLinkGuard(ctx, tx, actor, anchor, relation.ID, *field); err != nil {
			return err
		}
	}
	if relation.State != crossSpaceRelationActive || !source.Matches(relation.Source) || !target.Matches(relation.Target) {
		return crossSpaceLinkUnavailable()
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM cross_space_record_links WHERE tenant_id = $1 AND id = $2`, actor.TenantID, link.ID)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows == 0 {
		return err
	}
	if err := s.appendCrossSpaceLinkEvent(ctx, tx, actor, "work_item.cross_space_unlinked", link, relation, source, target); err != nil {
		return err
	}
	return transaction.Commit()
}

func (s *Service) lockCrossSpaceLinkProjects(ctx context.Context, tx *sql.Tx, actor actor, projectIDs ...string) error {
	_, err := s.collaborators.LinkWrite.LockWriteProjects(ctx, tx, actor, projectIDs)
	return err
}

func linkAutomationExecution(ctx context.Context, actor actor) *automationtx.InstallationExecution {
	return automationtx.InstallationExecutionForActor(ctx, automationmodel.Actor{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, TokenDigest: actor.TokenDigest,
	})
}

func staleCrossSpaceViewRelation() error {
	return conflict("stale_cross_space_relation_revision", "跨空间关系已变更，请重新打开关联视图")
}

func (s *Service) appendCrossSpaceLinkEvent(ctx context.Context, tx *sql.Tx, actor actor, eventType string, link crossspacebiz.CrossSpaceRecordLink, relation crossspacebiz.CrossSpaceRelation, source, target linkRecord) error {
	data := crossspacemodel.LinkEvent{
		Relation: relation, Source: source, Target: target,
		RelationID: link.RelationID, SourceProjectID: link.SourceProjectID, SourceRecordID: link.SourceRecordID,
		TargetProjectID: link.TargetProjectID, TargetRecordID: link.TargetRecordID,
	}
	for _, id := range []string{link.SourceProjectID, link.TargetProjectID} {
		if err := s.collaborators.LinkWrite.AppendLinkEvent(ctx, tx, actor, id, eventType, link.ID, data); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) checkCrossSpaceFieldLinkGuard(ctx context.Context, tx *sql.Tx, actor actor, record linkRecord, relationID string, guard crossspacebiz.CrossSpaceFieldLinkGuard) error {
	revision, err := s.collaborators.LinkWrite.ReadProjectConfigRevision(ctx, tx, actor.TenantID, record.ProjectID)
	if err != nil {
		return err
	}
	if revision != guard.ExpectedConfigRevision {
		return conflict("stale_config_revision", "项目配置已更新，请刷新工作项详情")
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, record.ProjectID)
	if err != nil {
		return err
	}
	if snapshot.Revision != guard.ExpectedCrossSpaceFieldBindingsRevision {
		return conflict("stale_cross_space_field_bindings_revision", "跨空间关联字段绑定已变更，请刷新工作项详情")
	}
	types, err := s.collaborators.Bindings.LoadFieldBindingTypes(ctx, tx, actor.TenantID, record.ProjectID, revision)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(types, func(kind crossspacemodel.FieldBindingType) bool { return kind.ID == record.TypeID })
	if index < 0 {
		return invalid("unknown_type", "请选择项目采用的工作项类型")
	}
	kind := types[index]
	if crossspacemodel.FieldRelationIDs(snapshot.Bindings, kind.ID)[guard.FieldID] != relationID ||
		!slices.ContainsFunc(kind.Fields, func(field crossspacemodel.ProjectCrossSpaceFieldDefinition) bool {
			return field.ID == guard.FieldID && field.Applies("detail", record.FlowKey)
		}) {
		return crossSpaceLinkUnavailable()
	}
	return nil
}

// WriteInitialLinks stages the new record's edges and evaluates deferred path proofs together.
func (s *Service) WriteInitialLinks(ctx context.Context, tx *sql.Tx, actor actor, input crossspacemodel.InitialLinksInput) error {
	ctx = s.transactionContext(ctx)
	var deferredPaths []crossSpacePathCheck
	for _, link := range input.Links {
		if input.ViewRelationID != "" && input.ViewRelationID == link.RelationID {
			// The links are already sorted by relation before acquiring these locks.
			relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, link.RelationID, true)
			if err != nil {
				return maskCrossSpaceLinkMissing(err)
			}
			if relation.Revision != input.ExpectedViewRelationRevision {
				return staleCrossSpaceViewRelation()
			}
		}
		if _, err := s.createCrossSpaceRecordLinkInTransaction(ctx, tx, actor, input.ProjectID, input.RecordID, link, nil, &deferredPaths); err != nil {
			return maskCrossSpaceLinkMissing(err)
		}
	}
	// Other submitted fields can stage the edges needed by these proofs.
	var overCapacity bool
	for _, path := range deferredPaths {
		if err := s.requireCrossSpacePath(ctx, tx, actor, path); err != nil {
			return err
		}
		overCapacity = overCapacity || path.overCapacity
	}
	if overCapacity {
		return crossSpaceLinkLimit()
	}
	return nil
}
