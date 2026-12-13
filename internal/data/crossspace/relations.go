package crossspace

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	crossSpaceRelationPending = crossspacemodel.RelationPending
	crossSpaceRelationActive  = crossspacemodel.RelationActive
	crossSpaceRelationRevoked = crossspacemodel.RelationRevoked
)

type CrossSpaceRelationEndpoint = crossspacemodel.CrossSpaceRelationEndpoint

const crossSpaceRelationColumns = `id, name, reverse_name,
	source_space_id, source_project_id, source_type_id, to_jsonb(source_workflow_ids),
	target_space_id, target_project_id, target_type_id, to_jsonb(target_workflow_ids),
	source_max, target_max, state, revision`

func scanCrossSpaceRelation(row platformdb.RowScanner) (crossspacebiz.CrossSpaceRelation, error) {
	return crossspacemodel.ScanRelation(row)
}

const crossSpaceRelationByIDSQL = `SELECT ` + crossSpaceRelationColumns + ` FROM cross_space_relations WHERE tenant_id = $1 AND id = $2`

func loadCrossSpaceRelation(ctx context.Context, tx *sql.Tx, tenantID, relationID string, lock bool) (crossspacebiz.CrossSpaceRelation, error) {
	var row *sql.Row
	if lock {
		row = tx.QueryRowContext(ctx, crossSpaceRelationByIDSQL+` FOR UPDATE`, tenantID, relationID)
	} else {
		row = tx.QueryRowContext(ctx, crossSpaceRelationByIDSQL, tenantID, relationID)
	}
	relation, err := scanCrossSpaceRelation(row)
	if platformdb.IsNoRows(err) {
		return crossspacebiz.CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	return relation, err
}

func crossSpaceRelationNotFound() error {
	return missing("cross_space_relation_not_found", "跨空间关系不存在或无法访问")
}

func crossSpaceRelationDefinitionNotFound() error {
	return missing("cross_space_relation_definition_not_found", "已发布的工作项类型或流程不存在或无法访问")
}

func (s *Service) CrossSpaceRelations(ctx context.Context, actor actor, spaceID string) ([]crossspacebiz.CrossSpaceRelation, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := s.collaborators.Relations.RequireSpaceAdmin(ctx, tx, actor, spaceID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+crossSpaceRelationColumns+`
		FROM cross_space_relations WHERE tenant_id = $1 AND (source_space_id = $2 OR target_space_id = $2)
		ORDER BY name, id`, actor.TenantID, spaceID)
	if err != nil {
		return nil, err
	}
	relations, err := platformdb.ScanRows(rows, scanCrossSpaceRelation)
	if err != nil {
		return nil, err
	}
	return relations, tx.Commit()
}

func (s *Service) CreateCrossSpaceRelation(ctx context.Context, actor actor, spaceID string, input crossspacebiz.CreateCrossSpaceRelationInput) (crossspacebiz.CrossSpaceRelation, error) {
	if err := crossspacemodel.NormalizeRelationInput(spaceID, &input); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	if err := s.collaborators.Relations.LockTenantDirectory(ctx, tx, actor.TenantID); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireSpaceAdmin(ctx, tx, actor, spaceID); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireEndpointProjectAdmin(ctx, tx, actor, input.Source); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireSpaceAccess(ctx, tx, actor, input.Target.SpaceID); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireProposalTargetRead(ctx, tx, actor, input.Target); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := lockCrossSpaceDefinitionProjects(ctx, tx, actor.TenantID, input.Source, input.Target); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.LockSpacePair(ctx, tx, actor.TenantID, spaceID, input.Target.SpaceID, true); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireSpaceAdmin(ctx, tx, actor, spaceID); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireEndpointProjectAdmin(ctx, tx, actor, input.Source); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireProposalTargetRead(ctx, tx, actor, input.Target); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.ValidateEndpoint(ctx, tx, actor, input.Source); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.ValidateEndpoint(ctx, tx, actor, input.Target); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	relation := crossspacebiz.CrossSpaceRelation{ID: uuid.NewString(), Name: input.Name, ReverseName: input.ReverseName,
		Source: input.Source, Target: input.Target, SourceMax: input.SourceMax, TargetMax: input.TargetMax,
		State: crossSpaceRelationPending, Revision: 1}
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_space_relations
		(tenant_id, id, name, reverse_name, source_space_id, source_project_id, source_type_id, source_workflow_ids,
		 target_space_id, target_project_id, target_type_id, target_workflow_ids, source_max, target_max, state, revision)
		VALUES ($1,$2,$3,$4,$5,$6,$7,COALESCE($8::text[],'{}'),$9,$10,$11,COALESCE($12::text[],'{}'),$13,$14,$15,$16)`,
		actor.TenantID, relation.ID, relation.Name, relation.ReverseName,
		relation.Source.SpaceID, relation.Source.ProjectID, relation.Source.TypeID, relation.Source.WorkflowIDs,
		relation.Target.SpaceID, relation.Target.ProjectID, relation.Target.TypeID, relation.Target.WorkflowIDs,
		relation.SourceMax, relation.TargetMax, relation.State, relation.Revision)
	if err != nil {
		var duplicate *pgconn.PgError
		if errors.As(err, &duplicate) && duplicate.Code == platformdb.SQLStateUniqueViolation && duplicate.ConstraintName == "cross_space_relations_live_name" {
			return crossspacebiz.CrossSpaceRelation{}, conflict("duplicate_cross_space_relation", "两端工作项之间已有同名有效关系")
		}
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.appendCrossSpaceRelationEvent(ctx, tx, actor, spaceID, relation, "project.cross_space_relation_proposed"); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	return relation, transaction.Commit()
}

func (s *Service) AcceptCrossSpaceRelation(ctx context.Context, actor actor, spaceID, id string, expectedRevision int64) (crossspacebiz.CrossSpaceRelation, error) {
	return s.transitionCrossSpaceRelation(ctx, actor, spaceID, id, expectedRevision, crossSpaceRelationActive)
}

func (s *Service) RevokeCrossSpaceRelation(ctx context.Context, actor actor, spaceID, id string, expectedRevision int64) (crossspacebiz.CrossSpaceRelation, error) {
	return s.transitionCrossSpaceRelation(ctx, actor, spaceID, id, expectedRevision, crossSpaceRelationRevoked)
}

func (s *Service) transitionCrossSpaceRelation(ctx context.Context, actor actor, spaceID, id string, expectedRevision int64, next string) (crossspacebiz.CrossSpaceRelation, error) {
	if expectedRevision < 1 {
		return crossspacebiz.CrossSpaceRelation{}, invalid("invalid_revision", "请提供有效的跨空间关系修订号")
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	if err := s.collaborators.Relations.LockTenantDirectory(ctx, tx, actor.TenantID); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireSpaceAdmin(ctx, tx, actor, spaceID); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, id, false)
	if err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if relation.Source.SpaceID != spaceID && relation.Target.SpaceID != spaceID {
		return crossspacebiz.CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	if next == crossSpaceRelationActive && relation.Target.SpaceID != spaceID {
		return crossspacebiz.CrossSpaceRelation{}, errs.Forbidden("cross_space_relation_target_required", "需要由目标空间管理员接受授权")
	}
	if err := lockCrossSpaceDefinitionProjects(ctx, tx, actor.TenantID, relation.Source, relation.Target); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	// The surviving side may revoke retained relationships, while acceptance requires both spaces.
	if err := s.collaborators.Relations.LockSpacePair(ctx, tx, actor.TenantID, relation.Source.SpaceID, relation.Target.SpaceID, next == crossSpaceRelationActive); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.collaborators.Relations.RequireSpaceAdmin(ctx, tx, actor, spaceID); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if next == crossSpaceRelationActive {
		if err := s.collaborators.Relations.RequireEndpointProjectAdmin(ctx, tx, actor, relation.Target); err != nil {
			return crossspacebiz.CrossSpaceRelation{}, err
		}
	}
	// The space pair serializes relation transitions. Check permission-group locks
	// before the relation UPDATE to match the lock order used by record writes.
	relation, err = loadCrossSpaceRelation(ctx, tx, actor.TenantID, id, false)
	if err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if relation.Revision != expectedRevision {
		return crossspacebiz.CrossSpaceRelation{}, conflict("stale_cross_space_relation_revision", "跨空间关系已更新，请刷新后重试")
	}
	if relation.State == next {
		return relation, transaction.Commit()
	}
	if relation.State == crossSpaceRelationRevoked || (next == crossSpaceRelationActive && relation.State != crossSpaceRelationPending) {
		return crossspacebiz.CrossSpaceRelation{}, conflict("invalid_cross_space_relation_state", "当前跨空间关系状态无法执行此操作")
	}
	eventType := "project.cross_space_relation_revoked"
	if next == crossSpaceRelationActive {
		if err := s.collaborators.Relations.ValidateEndpoint(ctx, tx, actor, relation.Source); err != nil {
			return crossspacebiz.CrossSpaceRelation{}, err
		}
		if err := s.collaborators.Relations.ValidateEndpoint(ctx, tx, actor, relation.Target); err != nil {
			return crossspacebiz.CrossSpaceRelation{}, err
		}
		eventType = "project.cross_space_relation_accepted"
	}
	relation.State, relation.Revision = next, relation.Revision+1
	if _, err := tx.ExecContext(ctx, `UPDATE cross_space_relations SET state = $3, revision = $4
		WHERE tenant_id = $1 AND id = $2`, actor.TenantID, id, relation.State, relation.Revision); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if err := s.appendCrossSpaceRelationEvent(ctx, tx, actor, spaceID, relation, eventType); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	return relation, transaction.Commit()
}

func lockCrossSpaceDefinitionProjects(ctx context.Context, tx *sql.Tx, tenantID string, endpoints ...CrossSpaceRelationEndpoint) error {
	ids, spaces := make([]string, 0, len(endpoints)), make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		ids, spaces = append(ids, endpoint.ProjectID), append(spaces, endpoint.SpaceID)
	}
	rows, err := tx.QueryContext(ctx, `SELECT project.id FROM projects project JOIN unnest($2::text[], $3::text[]) endpoint(id, space_id)
		ON (project.id, project.space_id) = (endpoint.id, endpoint.space_id)
		WHERE project.tenant_id = $1 ORDER BY project.id COLLATE "C" FOR UPDATE OF project`, tenantID, ids, spaces)
	if err != nil {
		return err
	}
	locked, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err == nil && len(locked) != len(ids) {
		return crossSpaceRelationDefinitionNotFound()
	}
	return err
}

func (s *Service) appendCrossSpaceRelationEvent(ctx context.Context, tx *sql.Tx, actor actor, initiator string, relation crossspacebiz.CrossSpaceRelation, eventType string) error {
	for _, endpoint := range []CrossSpaceRelationEndpoint{relation.Source, relation.Target} {
		data := map[string]any{
			"relationId": relation.ID, "state": relation.State, "revision": relation.Revision,
			"initiatedHere": initiator == endpoint.SpaceID,
		}
		if err := s.collaborators.Relations.AppendEvent(ctx, tx, actor, endpoint.ProjectID, eventType, "cross_space_relation", relation.ID, relation.Revision, data); err != nil {
			return err
		}
	}
	return nil
}
