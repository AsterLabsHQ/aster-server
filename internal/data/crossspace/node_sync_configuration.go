package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	CrossSpaceNodeSyncAssignees            = crossspacemodel.CrossSpaceNodeSyncAssignees
	CrossSpaceNodeSyncAssigneesAndSchedule = crossspacemodel.CrossSpaceNodeSyncAssigneesAndSchedule
)

type (
	CrossSpaceNodeSyncNodeRef        = crossspacemodel.CrossSpaceNodeSyncNodeRef
	CrossSpaceNodeSyncGrantNode      = crossspacemodel.CrossSpaceNodeSyncGrantNode
	CrossSpaceNodeSyncRule           = crossspacemodel.CrossSpaceNodeSyncRule
	CrossSpaceNodeSyncCatalogRole    = crossspacemodel.CrossSpaceNodeSyncCatalogRole
	CrossSpaceNodeSyncCatalogNode    = crossspacemodel.CrossSpaceNodeSyncCatalogNode
	CrossSpaceNodeSyncGrant          = crossspacemodel.CrossSpaceNodeSyncGrant
	CrossSpaceNodeSyncGrantScope     = crossspacemodel.CrossSpaceNodeSyncGrantScope
	CrossSpaceNodeSyncAssignment     = crossspacemodel.CrossSpaceNodeSyncAssignment
	CrossSpaceNodeSyncAssignmentRole = crossspacemodel.CrossSpaceNodeSyncAssignmentRole
	CrossSpaceNodeSyncRules          = crossspacemodel.CrossSpaceNodeSyncRules
)

func (s *Service) ListCrossSpaceNodeSync(ctx context.Context, actor actor, spaceID, relationID string) ([]crossspacebiz.CrossSpaceNodeSyncDirection, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	relation, err := s.crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, false)
	if err != nil {
		return nil, err
	}
	states, err := loadCrossSpaceNodeSyncDirections(ctx, tx, actor.TenantID, relation.ID)
	if err != nil {
		return nil, err
	}
	result := make([]crossspacebiz.CrossSpaceNodeSyncDirection, 0, 2)
	for _, direction := range []string{CrossSpaceSyncSourceToTarget, CrossSpaceSyncTargetToSource} {
		state := states[direction]
		state.Direction = direction
		state, err = s.projectCrossSpaceNodeSync(ctx, tx, actor.TenantID, spaceID, relation, state)
		if err != nil {
			return nil, err
		}
		result = append(result, state)
	}
	return result, tx.Commit()
}

func (s *Service) SetCrossSpaceNodeSyncGrant(ctx context.Context, actor actor, spaceID, relationID, direction string,
	input crossspacebiz.CrossSpaceNodeSyncGrantInput) (crossspacebiz.CrossSpaceNodeSyncDirection, error) {
	if input.ExpectedRevision < 0 || input.ExpectedDefinitionRevision < 0 {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, invalid("invalid_revision", "请提供有效的节点同步授权修订号")
	}
	return s.changeCrossSpaceNodeSync(ctx, actor, spaceID, relationID, direction, true,
		func(relation crossspacebiz.CrossSpaceRelation, source, _ CrossSpaceRelationEndpoint, state *crossspacebiz.CrossSpaceNodeSyncDirection, tx *sql.Tx) (bool, error) {
			if state.Grant.Revision != input.ExpectedRevision {
				return false, staleCrossSpaceNodeSyncGrant()
			}
			next := state.Grant
			next.Enabled = input.Enabled
			if next.Enabled {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceSyncRelationInactive()
				}
				catalog, err := s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				if input.ExpectedDefinitionRevision != catalog.Revision {
					return false, staleCrossSpaceNodeSyncDefinition()
				}
				next.Scopes, err = crossspacemodel.ResolveCrossSpaceNodeSyncGrant(input.Nodes, catalog)
				if err != nil {
					return false, err
				}
			}
			if next.Enabled == state.Grant.Enabled && reflect.DeepEqual(next.Scopes, state.Grant.Scopes) {
				return false, nil
			}
			next.Revision++
			state.Grant = next
			return true, nil
		})
}

func (s *Service) SetCrossSpaceNodeSyncRules(ctx context.Context, actor actor, spaceID, relationID, direction string,
	input crossspacebiz.CrossSpaceNodeSyncRulesInput) (crossspacebiz.CrossSpaceNodeSyncDirection, error) {
	if input.ExpectedRevision < 0 || input.ExpectedGrantRevision < 0 || input.ExpectedDefinitionRevision < 0 {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, invalid("invalid_revision", "请提供有效的节点同步规则和授权修订号")
	}
	return s.changeCrossSpaceNodeSync(ctx, actor, spaceID, relationID, direction, false,
		func(relation crossspacebiz.CrossSpaceRelation, source, target CrossSpaceRelationEndpoint, state *crossspacebiz.CrossSpaceNodeSyncDirection, tx *sql.Tx) (bool, error) {
			if state.Rule.Revision != input.ExpectedRevision {
				return false, conflict("stale_cross_space_node_sync_rule_revision", "节点同步规则已更新，请刷新后重试")
			}
			next := state.Rule
			next.Enabled = input.Enabled
			if input.Rules != nil {
				var err error
				next.Rules, err = crossspacemodel.NormalizeCrossSpaceNodeSyncRules(input.Rules, state.Rule.Rules)
				if err != nil {
					return false, err
				}
			}
			// Saved settings can be disabled after the relation or grant ends.
			if next.Enabled || !reflect.DeepEqual(next.Rules, state.Rule.Rules) {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceSyncRelationInactive()
				}
				if state.Grant.Revision != input.ExpectedGrantRevision {
					return false, staleCrossSpaceNodeSyncGrant()
				}
				sourceCatalog, err := s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				if !crossspacemodel.CrossSpaceNodeSyncGrantCurrent(state.Grant, sourceCatalog) {
					return false, conflict("cross_space_node_sync_grant_unavailable", "对端尚未提供有效的节点同步授权")
				}
				targetCatalog, err := s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, actor.TenantID, target)
				if err != nil {
					return false, err
				}
				if input.ExpectedDefinitionRevision != targetCatalog.Revision {
					return false, staleCrossSpaceNodeSyncDefinition()
				}
				if next.Enabled && len(next.Rules) == 0 {
					return false, crossspacemodel.InvalidCrossSpaceNodeSyncRules()
				}
				if input.Rules != nil {
					for i := range next.Rules {
						assignment, allowed := crossspacemodel.CrossSpaceNodeSyncRuleTarget(next.Rules[i], state.Grant, targetCatalog)
						if !allowed {
							return false, crossspacemodel.InvalidCrossSpaceNodeSyncRules()
						}
						next.Rules[i].TargetAssignment = assignment
					}
				} else if !crossspacemodel.CrossSpaceNodeSyncRulesAllowed(next.Rules, state.Grant, targetCatalog) {
					return false, crossspacemodel.InvalidCrossSpaceNodeSyncRules()
				}
				next.GrantRevision = state.Grant.Revision
			}
			if reflect.DeepEqual(next, state.Rule) {
				return false, nil
			}
			next.Revision++
			state.Rule = next
			return true, nil
		})
}

func staleCrossSpaceNodeSyncGrant() error {
	return conflict("stale_cross_space_node_sync_grant_revision", "节点同步授权已更新，请刷新后重试")
}

func staleCrossSpaceNodeSyncDefinition() error {
	return conflict("stale_cross_space_node_sync_definition_revision", "当前项目的工作流定义已发布新版，请刷新后确认节点同步配置")
}

type crossSpaceNodeSyncChange func(crossspacebiz.CrossSpaceRelation, CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint, *crossspacebiz.CrossSpaceNodeSyncDirection, *sql.Tx) (bool, error)

func (s *Service) changeCrossSpaceNodeSync(ctx context.Context, actor actor, spaceID, relationID, direction string,
	grant bool, change crossSpaceNodeSyncChange) (crossspacebiz.CrossSpaceNodeSyncDirection, error) {
	if direction != CrossSpaceSyncSourceToTarget && direction != CrossSpaceSyncTargetToSource {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, invalid("invalid_cross_space_node_sync_direction", "请选择跨空间节点同步方向")
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	relation, err := s.crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, true)
	if err != nil {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
	}
	source, target := crossSpaceSyncEndpoints(relation, direction)
	if (grant && source.SpaceID != spaceID) || (!grant && target.SpaceID != spaceID) {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, errs.Forbidden("cross_space_node_sync_side_forbidden", "当前空间无权修改此节点同步方向的配置")
	}
	states, err := loadCrossSpaceNodeSyncDirections(ctx, tx, actor.TenantID, relation.ID)
	if err != nil {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
	}
	state := states[direction]
	state.Direction = direction
	changed, err := change(relation, source, target, &state, tx)
	if err != nil {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
	}
	if changed {
		if err := persistCrossSpaceNodeSyncDirection(ctx, tx, actor.TenantID, relation.ID, state); err != nil {
			return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
		}
		if err := s.auditCrossSpaceNodeSyncChange(ctx, tx, actor, spaceID, relation, state, grant); err != nil {
			return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
		}
	}
	result, err := s.projectCrossSpaceNodeSync(ctx, tx, actor.TenantID, spaceID, relation, state)
	if err != nil {
		return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
	}
	return result, transaction.Commit()
}

func (s *Service) projectCrossSpaceNodeSync(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	relation crossspacebiz.CrossSpaceRelation, state crossspacebiz.CrossSpaceNodeSyncDirection) (crossspacebiz.CrossSpaceNodeSyncDirection, error) {
	source, target := crossSpaceSyncEndpoints(relation, state.Direction)
	state.SourceSpaceID, state.TargetSpaceID = source.SpaceID, target.SpaceID
	var sourceCatalog, targetCatalog crossspacemodel.NodeSyncCatalog
	active := relation.State == crossSpaceRelationActive
	var err error
	if spaceID == source.SpaceID || (active && state.Grant.Enabled) {
		sourceCatalog, err = s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, tenantID, source)
		if err != nil {
			return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
		}
	}
	if spaceID == target.SpaceID || (active && state.Rule.Enabled) {
		targetCatalog, err = s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, tenantID, target)
		if err != nil {
			return crossspacebiz.CrossSpaceNodeSyncDirection{}, err
		}
	}
	state.DefinitionRevision = targetCatalog.Revision
	if spaceID == source.SpaceID {
		state.DefinitionRevision = sourceCatalog.Revision
	}
	if !active {
		sourceCatalog, targetCatalog = crossspacemodel.NodeSyncCatalog{}, crossspacemodel.NodeSyncCatalog{}
	}
	state.Grant.Current = crossspacemodel.CrossSpaceNodeSyncGrantCurrent(state.Grant, sourceCatalog)
	state.Effective = state.Grant.Current && state.Rule.Enabled && state.Rule.GrantRevision == state.Grant.Revision &&
		len(state.Rule.Rules) != 0 && crossspacemodel.CrossSpaceNodeSyncRulesAllowed(state.Rule.Rules, state.Grant, targetCatalog)
	if spaceID == source.SpaceID {
		state.SourceNodes = sourceCatalog.SourceNodes()
		state.Grant.Nodes = crossSpaceNodeSyncGrantNodes(state.Grant.Scopes)
		state.Rule.Rules = nil
	} else {
		state.TargetNodes = targetCatalog.Nodes
		if state.Grant.Current {
			state.Grant.Nodes = crossSpaceNodeSyncGrantNodes(state.Grant.Scopes)
			for _, scope := range state.Grant.Scopes {
				node := sourceCatalog.ByRef[scope.CrossSpaceNodeSyncNodeRef]
				node.TargetRoles = nil
				state.SourceNodes = append(state.SourceNodes, node)
			}
			state.Rule.Rules = slices.DeleteFunc(slices.Clone(state.Rule.Rules), func(rule CrossSpaceNodeSyncRule) bool {
				return !slices.ContainsFunc(state.Grant.Nodes, func(node CrossSpaceNodeSyncGrantNode) bool {
					return node.CrossSpaceNodeSyncNodeRef == rule.Source
				})
			})
		} else {
			state.Rule.Rules = nil
		}
	}
	state.Grant.Scopes = nil
	return state, nil
}

func crossSpaceNodeSyncGrantNodes(scopes []CrossSpaceNodeSyncGrantScope) []CrossSpaceNodeSyncGrantNode {
	var result []CrossSpaceNodeSyncGrantNode
	for _, scope := range scopes {
		result = append(result, scope.CrossSpaceNodeSyncGrantNode)
	}
	return result
}

type crossSpaceNodeSyncStoredRule struct {
	CrossSpaceNodeSyncRule
	TargetAssignment CrossSpaceNodeSyncAssignment `json:"targetAssignment"`
}

func loadCrossSpaceNodeSyncDirections(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (map[string]crossspacebiz.CrossSpaceNodeSyncDirection, error) {
	rows, err := tx.QueryContext(ctx, `SELECT direction, grant_revision, grant_enabled, grant_nodes, rule_revision, rule_grant_revision, rule_enabled, rules
		FROM cross_space_node_sync_directions WHERE (tenant_id, relation_id) = ($1, $2)`, tenantID, relationID)
	if err != nil {
		return nil, err
	}
	directions, err := platformdb.ScanRows(rows, func(row scanner) (crossspacebiz.CrossSpaceNodeSyncDirection, error) {
		var state crossspacebiz.CrossSpaceNodeSyncDirection
		var grants, rules []byte
		err := row.Scan(&state.Direction, &state.Grant.Revision, &state.Grant.Enabled, &grants,
			&state.Rule.Revision, &state.Rule.GrantRevision, &state.Rule.Enabled, &rules)
		if err != nil {
			return state, err
		}
		if err := json.Unmarshal(grants, &state.Grant.Scopes); err != nil {
			return state, err
		}
		var stored []crossSpaceNodeSyncStoredRule
		if err := json.Unmarshal(rules, &stored); err != nil {
			return state, err
		}
		for _, rule := range stored {
			rule.CrossSpaceNodeSyncRule.TargetAssignment = rule.TargetAssignment
			state.Rule.Rules = append(state.Rule.Rules, rule.CrossSpaceNodeSyncRule)
		}
		return state, nil
	})
	if err != nil {
		return nil, err
	}
	return indexDirectionRows(directions, func(row crossspacebiz.CrossSpaceNodeSyncDirection) string { return row.Direction }), nil
}

func persistCrossSpaceNodeSyncDirection(ctx context.Context, tx *sql.Tx, tenantID, relationID string, state crossspacebiz.CrossSpaceNodeSyncDirection) error {
	grants, err := json.Marshal(append([]CrossSpaceNodeSyncGrantScope{}, state.Grant.Scopes...))
	if err != nil {
		return err
	}
	stored := make([]crossSpaceNodeSyncStoredRule, 0, len(state.Rule.Rules))
	for _, rule := range state.Rule.Rules {
		stored = append(stored, crossSpaceNodeSyncStoredRule{CrossSpaceNodeSyncRule: rule, TargetAssignment: rule.TargetAssignment})
	}
	rules, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_space_node_sync_directions (tenant_id, relation_id, direction,
		grant_revision, grant_enabled, grant_nodes, rule_revision, rule_grant_revision, rule_enabled, rules)
		VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9,$10::jsonb)
		ON CONFLICT (tenant_id, relation_id, direction) DO UPDATE SET grant_revision = excluded.grant_revision,
		grant_enabled = excluded.grant_enabled, grant_nodes = excluded.grant_nodes,
		rule_revision = excluded.rule_revision, rule_grant_revision = excluded.rule_grant_revision,
		rule_enabled = excluded.rule_enabled, rules = excluded.rules`, tenantID, relationID, state.Direction,
		state.Grant.Revision, state.Grant.Enabled, string(grants), state.Rule.Revision, state.Rule.GrantRevision, state.Rule.Enabled, string(rules))
	return err
}

func (s *Service) auditCrossSpaceNodeSyncChange(ctx context.Context, tx *sql.Tx, actor actor, initiator string, relation crossspacebiz.CrossSpaceRelation,
	state crossspacebiz.CrossSpaceNodeSyncDirection, grant bool) error {
	eventType, resourceType := "project.cross_space_node_sync_rules_updated", "cross_space_node_sync_rule"
	revision, enabled := state.Rule.Revision, state.Rule.Enabled
	if grant {
		eventType, resourceType = "project.cross_space_node_sync_grant_updated", "cross_space_node_sync_grant"
		revision, enabled = state.Grant.Revision, state.Grant.Enabled
	}
	for _, endpoint := range []CrossSpaceRelationEndpoint{relation.Source, relation.Target} {
		metadata := map[string]any{"relationId": relation.ID, "direction": state.Direction, "revision": revision,
			"enabled": enabled, "initiatedHere": endpoint.SpaceID == initiator}
		if err := s.collaborators.Relations.AppendEvent(ctx, tx, actor, endpoint.ProjectID, eventType, resourceType, relation.ID, revision, metadata); err != nil {
			return err
		}
	}
	return nil
}
