package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	CrossSpaceSyncSourceToTarget = crossspacemodel.CrossSpaceSyncSourceToTarget
	CrossSpaceSyncTargetToSource = crossspacemodel.CrossSpaceSyncTargetToSource
)

type (
	CrossSpaceSyncField        = crossspacemodel.CrossSpaceSyncField
	CrossSpaceSyncWorkflow     = crossspacemodel.CrossSpaceSyncWorkflow
	CrossSpaceSyncFieldMapping = crossspacemodel.CrossSpaceSyncFieldMapping
	CrossSpaceSyncGrant        = crossspacemodel.CrossSpaceSyncGrant
	CrossSpaceSyncRule         = crossspacemodel.CrossSpaceSyncRule
	CrossSpaceSyncOption       = crossspacemodel.CrossSpaceSyncOption
)

func (s *Service) ListCrossSpaceSync(ctx context.Context, actor actor, spaceID, relationID string) ([]crossspacebiz.CrossSpaceSyncDirection, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	relation, err := s.crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, false)
	if err != nil {
		return nil, err
	}
	states, err := loadCrossSpaceSyncDirections(ctx, tx, actor.TenantID, relationID)
	if err != nil {
		return nil, err
	}
	result := make([]crossspacebiz.CrossSpaceSyncDirection, 0, 2)
	for _, direction := range []string{CrossSpaceSyncSourceToTarget, CrossSpaceSyncTargetToSource} {
		state, err := s.projectCrossSpaceSyncDirection(ctx, tx, actor.TenantID, spaceID, relation, direction, states[direction])
		if err != nil {
			return nil, err
		}
		result = append(result, state)
	}
	return result, tx.Commit()
}

func (s *Service) SetCrossSpaceSyncGrant(ctx context.Context, actor actor, spaceID, relationID, direction string,
	input crossspacebiz.CrossSpaceSyncGrantInput) (crossspacebiz.CrossSpaceSyncDirection, error) {
	if input.ExpectedRevision < 0 {
		return crossspacebiz.CrossSpaceSyncDirection{}, invalid("invalid_revision", "请提供有效的同步授权修订号")
	}
	return s.changeCrossSpaceSync(ctx, actor, spaceID, relationID, direction, true,
		func(ctx context.Context, tx *sql.Tx, relation crossspacebiz.CrossSpaceRelation, source, target CrossSpaceRelationEndpoint, state *crossspacebiz.CrossSpaceSyncDirection) (bool, error) {
			if state.Grant.Revision != input.ExpectedRevision {
				return false, conflict("stale_cross_space_sync_grant_revision", "同步授权已更新，请刷新后重试")
			}
			next := state.Grant
			next.Enabled = input.Enabled
			if input.Enabled {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceSyncRelationInactive()
				}
				catalog, err := s.collaborators.Sync.LoadSyncCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				next.WorkflowIDs, next.Fields, err = crossspacemodel.ResolveCrossSpaceSyncGrant(input, catalog)
				if err != nil {
					return false, err
				}
			}
			if reflect.DeepEqual(state.Grant, next) {
				return false, nil
			}
			next.Revision++
			state.Grant = next
			return true, nil
		})
}

func (s *Service) SetCrossSpaceSyncRule(ctx context.Context, actor actor, spaceID, relationID, direction string,
	input crossspacebiz.CrossSpaceSyncRuleInput) (crossspacebiz.CrossSpaceSyncDirection, error) {
	if input.ExpectedRevision < 0 || input.ExpectedGrantRevision < 0 {
		return crossspacebiz.CrossSpaceSyncDirection{}, invalid("invalid_revision", "请提供有效的同步规则和授权修订号")
	}
	mappings, err := crossspacemodel.NormalizeCrossSpaceSyncMappings(input.Mappings)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncDirection{}, err
	}
	return s.changeCrossSpaceSync(ctx, actor, spaceID, relationID, direction, false,
		func(ctx context.Context, tx *sql.Tx, relation crossspacebiz.CrossSpaceRelation, source, target CrossSpaceRelationEndpoint, state *crossspacebiz.CrossSpaceSyncDirection) (bool, error) {
			if state.Rule.Revision != input.ExpectedRevision {
				return false, conflict("stale_cross_space_sync_rule_revision", "同步规则已更新，请刷新后重试")
			}
			next := state.Rule
			next.Enabled = input.Enabled
			// Stopping a rule is always possible, including after grant or relation revocation.
			if input.Enabled || (input.Mappings != nil && !reflect.DeepEqual(mappings, state.Rule.Mappings)) {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceSyncRelationInactive()
				}
				if state.Grant.Revision != input.ExpectedGrantRevision {
					return false, conflict("stale_cross_space_sync_grant_revision", "同步授权已更新，请刷新后重新选择映射")
				}
				sourceCatalog, err := s.collaborators.Sync.LoadSyncCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				if !crossspacemodel.CrossSpaceSyncGrantCurrent(state.Grant, sourceCatalog) {
					return false, conflict("cross_space_sync_grant_unavailable", "对端尚未提供有效的同步授权")
				}
				targetCatalog, err := s.collaborators.Sync.LoadSyncCatalog(ctx, tx, actor.TenantID, target)
				if err != nil {
					return false, err
				}
				if (input.Enabled && len(mappings) == 0) || !crossspacemodel.CrossSpaceSyncMappingsValid(mappings, state.Grant.Fields, targetCatalog.Fields) {
					return false, invalid("invalid_cross_space_sync_mappings", "请选择已授权且同类型的字段，完整配置选项映射")
				}
				next.GrantRevision = state.Grant.Revision
				next.Mappings = mappings
			}
			if reflect.DeepEqual(state.Rule, next) {
				return false, nil
			}
			next.Revision++
			state.Rule = next
			return true, nil
		})
}

type crossSpaceSyncChange func(context.Context, *sql.Tx, crossspacebiz.CrossSpaceRelation, CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint, *crossspacebiz.CrossSpaceSyncDirection) (bool, error)

func (s *Service) changeCrossSpaceSync(ctx context.Context, actor actor, spaceID, relationID, direction string,
	grant bool, change crossSpaceSyncChange) (crossspacebiz.CrossSpaceSyncDirection, error) {
	if direction != CrossSpaceSyncSourceToTarget && direction != CrossSpaceSyncTargetToSource {
		return crossspacebiz.CrossSpaceSyncDirection{}, invalid("invalid_cross_space_sync_direction", "请选择跨空间同步方向")
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncDirection{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	relation, err := s.crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, true)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncDirection{}, err
	}
	source, target := crossSpaceSyncEndpoints(relation, direction)
	if grant && source.SpaceID != spaceID || !grant && target.SpaceID != spaceID {
		return crossspacebiz.CrossSpaceSyncDirection{}, errs.Forbidden("cross_space_sync_side_forbidden", "当前空间无权修改此同步方向的配置")
	}
	states, err := loadCrossSpaceSyncDirections(ctx, tx, actor.TenantID, relationID)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncDirection{}, err
	}
	state := states[direction]
	state.Direction = direction
	changed, err := change(ctx, tx, relation, source, target, &state)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncDirection{}, err
	}
	if changed {
		if err := persistCrossSpaceSyncDirection(ctx, tx, actor.TenantID, relationID, state); err != nil {
			return crossspacebiz.CrossSpaceSyncDirection{}, err
		}
		if err := s.auditCrossSpaceSyncChange(ctx, tx, actor, spaceID, relation, state, grant); err != nil {
			return crossspacebiz.CrossSpaceSyncDirection{}, err
		}
	}
	result, err := s.projectCrossSpaceSyncDirection(ctx, tx, actor.TenantID, spaceID, relation, direction, state)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncDirection{}, err
	}
	return result, transaction.Commit()
}

func (s *Service) crossSpaceSyncRelation(ctx context.Context, tx *sql.Tx, actor actor, spaceID, relationID string, write bool) (crossspacebiz.CrossSpaceRelation, error) {
	if !crossspacemodel.ValidIdentifier(spaceID) || !crossspacemodel.ValidIdentifier(relationID) {
		return crossspacebiz.CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	if write {
		if err := s.collaborators.Relations.LockTenantDirectory(ctx, tx, actor.TenantID); err != nil {
			return crossspacebiz.CrossSpaceRelation{}, err
		}
	}
	if err := s.collaborators.Relations.RequireSpaceAdmin(ctx, tx, actor, spaceID); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, relationID, false)
	if err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if relation.Source.SpaceID != spaceID && relation.Target.SpaceID != spaceID {
		return crossspacebiz.CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	endpoint := relation.Source
	if relation.Target.SpaceID == spaceID {
		endpoint = relation.Target
	}
	if write {
		if err := lockCrossSpaceDefinitionProjects(ctx, tx, actor.TenantID, relation.Source, relation.Target); err != nil {
			return crossspacebiz.CrossSpaceRelation{}, err
		}
		// Both space audit rows reference their spaces. Pair locking before the
		// relation also serializes approval, revocation, and publication changes.
		if err := s.collaborators.Relations.LockSpacePair(ctx, tx, actor.TenantID, relation.Source.SpaceID, relation.Target.SpaceID, true); err != nil {
			return crossspacebiz.CrossSpaceRelation{}, err
		}
		if err := s.collaborators.Relations.RequireSpaceAdmin(ctx, tx, actor, spaceID); err != nil {
			return crossspacebiz.CrossSpaceRelation{}, err
		}
	}
	if err := s.collaborators.Relations.RequireEndpointProjectAdmin(ctx, tx, actor, endpoint); err != nil {
		return crossspacebiz.CrossSpaceRelation{}, err
	}
	if write {
		return loadCrossSpaceRelation(ctx, tx, actor.TenantID, relationID, true)
	}
	return relation, nil
}

func crossSpaceSyncRelationInactive() error {
	return conflict("cross_space_sync_relation_inactive", "跨空间关系尚未生效或已撤销")
}

func crossSpaceSyncEndpoints(relation crossspacebiz.CrossSpaceRelation, direction string) (CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint) {
	return crossspacemodel.SyncEndpoints(relation, direction)
}

func (s *Service) projectCrossSpaceSyncDirection(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	relation crossspacebiz.CrossSpaceRelation, direction string, state crossspacebiz.CrossSpaceSyncDirection) (crossspacebiz.CrossSpaceSyncDirection, error) {
	source, target := crossSpaceSyncEndpoints(relation, direction)
	state.Direction, state.SourceSpaceID, state.TargetSpaceID = direction, source.SpaceID, target.SpaceID
	var sourceCatalog, targetCatalog crossspacemodel.SyncCatalog
	if relation.State == crossSpaceRelationActive {
		if state.Grant.Enabled || spaceID == source.SpaceID {
			var err error
			sourceCatalog, err = s.collaborators.Sync.LoadSyncCatalog(ctx, tx, tenantID, source)
			if err != nil {
				return crossspacebiz.CrossSpaceSyncDirection{}, err
			}
		}
		if state.Rule.Enabled || spaceID == target.SpaceID {
			var err error
			targetCatalog, err = s.collaborators.Sync.LoadSyncCatalog(ctx, tx, tenantID, target)
			if err != nil {
				return crossspacebiz.CrossSpaceSyncDirection{}, err
			}
		}
	}
	state.Grant.Current = crossspacemodel.CrossSpaceSyncGrantCurrent(state.Grant, sourceCatalog)
	state.Effective = state.Grant.Current && state.Rule.Enabled && state.Rule.GrantRevision == state.Grant.Revision &&
		crossspacemodel.CrossSpaceSyncMappingsValid(state.Rule.Mappings, state.Grant.Fields, targetCatalog.Fields)
	if spaceID == source.SpaceID {
		state.SourceFields, state.SourceWorkflows = sourceCatalog.Fields, sourceCatalog.Workflows
		state.Rule.Mappings = nil
	} else {
		state.TargetFields = targetCatalog.Fields
		if !state.Grant.Current {
			state.Grant.Fields, state.Grant.WorkflowIDs = nil, nil
			state.Rule.Mappings = nil
		} else {
			state.Rule.Mappings = crossspacemodel.ProjectCrossSpaceSyncMappings(state.Rule.Mappings, state.Grant.Fields)
		}
	}
	return state, nil
}

func loadCrossSpaceSyncDirections(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (map[string]crossspacebiz.CrossSpaceSyncDirection, error) {
	rows, err := tx.QueryContext(ctx, `SELECT direction, grant_revision, grant_enabled, to_jsonb(grant_workflow_ids), grant_fields,
		rule_revision, rule_grant_revision, rule_enabled, rule_mappings FROM cross_space_sync_directions
		WHERE tenant_id = $1 AND relation_id = $2`, tenantID, relationID)
	if err != nil {
		return nil, err
	}
	directions, err := platformdb.ScanRows(rows, func(row scanner) (crossspacebiz.CrossSpaceSyncDirection, error) {
		var state crossspacebiz.CrossSpaceSyncDirection
		var workflows, fields, mappings []byte
		if err := row.Scan(&state.Direction, &state.Grant.Revision, &state.Grant.Enabled, &workflows, &fields,
			&state.Rule.Revision, &state.Rule.GrantRevision, &state.Rule.Enabled, &mappings); err != nil {
			return state, err
		}
		if err := json.Unmarshal(workflows, &state.Grant.WorkflowIDs); err != nil {
			return state, err
		}
		if err := json.Unmarshal(fields, &state.Grant.Fields); err != nil {
			return state, err
		}
		if err := json.Unmarshal(mappings, &state.Rule.Mappings); err != nil {
			return state, err
		}
		if len(state.Grant.WorkflowIDs) == 0 {
			state.Grant.WorkflowIDs = nil
		}
		if len(state.Grant.Fields) == 0 {
			state.Grant.Fields = nil
		}
		if len(state.Rule.Mappings) == 0 {
			state.Rule.Mappings = nil
		}
		return state, nil
	})
	if err != nil {
		return nil, err
	}
	return indexDirectionRows(directions, func(row crossspacebiz.CrossSpaceSyncDirection) string { return row.Direction }), nil
}

func persistCrossSpaceSyncDirection(ctx context.Context, tx *sql.Tx, tenantID, relationID string, state crossspacebiz.CrossSpaceSyncDirection) error {
	fields, err := json.Marshal(append([]CrossSpaceSyncField{}, state.Grant.Fields...))
	if err != nil {
		return err
	}
	mappings, err := json.Marshal(append([]CrossSpaceSyncFieldMapping{}, state.Rule.Mappings...))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_space_sync_directions
		(tenant_id, relation_id, direction, grant_revision, grant_enabled, grant_workflow_ids, grant_fields,
		 rule_revision, rule_grant_revision, rule_enabled, rule_mappings)
		VALUES ($1,$2,$3,$4,$5,COALESCE($6::text[], '{}'),$7::jsonb,$8,$9,$10,$11::jsonb)
		ON CONFLICT (tenant_id, relation_id, direction) DO UPDATE SET
		grant_revision = excluded.grant_revision, grant_enabled = excluded.grant_enabled,
		grant_workflow_ids = excluded.grant_workflow_ids, grant_fields = excluded.grant_fields,
		rule_revision = excluded.rule_revision, rule_grant_revision = excluded.rule_grant_revision,
		rule_enabled = excluded.rule_enabled, rule_mappings = excluded.rule_mappings`, tenantID, relationID, state.Direction,
		state.Grant.Revision, state.Grant.Enabled, state.Grant.WorkflowIDs, string(fields),
		state.Rule.Revision, state.Rule.GrantRevision, state.Rule.Enabled, string(mappings))
	return err
}

func (s *Service) auditCrossSpaceSyncChange(ctx context.Context, tx *sql.Tx, actor actor, initiator string, relation crossspacebiz.CrossSpaceRelation,
	state crossspacebiz.CrossSpaceSyncDirection, grant bool) error {
	eventType, resourceType := "project.cross_space_sync_rule_updated", "cross_space_sync_rule"
	revision, enabled := state.Rule.Revision, state.Rule.Enabled
	if grant {
		eventType, resourceType = "project.cross_space_sync_grant_updated", "cross_space_sync_grant"
		revision, enabled = state.Grant.Revision, state.Grant.Enabled
	}
	for _, endpoint := range []CrossSpaceRelationEndpoint{relation.Source, relation.Target} {
		details := map[string]any{
			"relationId": relation.ID, "direction": state.Direction, "revision": revision,
			"enabled": enabled, "initiatedHere": endpoint.SpaceID == initiator,
		}
		if err := s.collaborators.Relations.AppendEvent(ctx, tx, actor, endpoint.ProjectID, eventType, resourceType, relation.ID, revision, details); err != nil {
			return err
		}
	}
	return nil
}

func indexDirectionRows[T any](rows []T, direction func(T) string) map[string]T {
	result := make(map[string]T, len(rows))
	for _, row := range rows {
		result[direction(row)] = row
	}
	return result
}
