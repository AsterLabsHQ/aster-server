package store

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
)

const (
	CrossSpaceNodeSyncAssignees            = "assignees"
	CrossSpaceNodeSyncAssigneesAndSchedule = "assignees_and_schedule"
	maxCrossSpaceNodeSyncEntries           = 80
)

type CrossSpaceNodeSyncNodeRef struct {
	WorkflowID string `json:"workflowId"`
	NodeID     string `json:"nodeId"`
}

type CrossSpaceNodeSyncGrantNode struct {
	CrossSpaceNodeSyncNodeRef
	IncludeSchedule bool `json:"includeSchedule"`
}

type CrossSpaceNodeSyncRule struct {
	ID               string                    `json:"id,omitempty"`
	Name             string                    `json:"name"`
	Source           CrossSpaceNodeSyncNodeRef `json:"source"`
	Target           CrossSpaceNodeSyncNodeRef `json:"target"`
	TargetRoleID     string                    `json:"targetRoleId,omitempty"`
	Mode             string                    `json:"mode"`
	targetAssignment crossSpaceNodeSyncAssignment
}

type CrossSpaceNodeSyncGrantInput struct {
	ExpectedRevision           int64                         `json:"expectedRevision"`
	ExpectedDefinitionRevision int64                         `json:"expectedDefinitionRevision"`
	Enabled                    bool                          `json:"enabled"`
	Nodes                      []CrossSpaceNodeSyncGrantNode `json:"nodes,omitzero"`
}

type CrossSpaceNodeSyncRulesInput struct {
	ExpectedRevision           int64                    `json:"expectedRevision"`
	ExpectedGrantRevision      int64                    `json:"expectedGrantRevision"`
	ExpectedDefinitionRevision int64                    `json:"expectedDefinitionRevision"`
	Enabled                    bool                     `json:"enabled"`
	Rules                      []CrossSpaceNodeSyncRule `json:"rules,omitzero"`
}

type CrossSpaceNodeSyncCatalogRole struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Multiple bool   `json:"multiple,omitempty"`
}

type CrossSpaceNodeSyncCatalogNode struct {
	CrossSpaceNodeSyncNodeRef
	WorkflowName string                          `json:"workflowName"`
	NodeName     string                          `json:"nodeName"`
	AssigneeMode string                          `json:"assigneeMode"`
	Milestone    bool                            `json:"milestone,omitempty"`
	TargetRoles  []CrossSpaceNodeSyncCatalogRole `json:"targetRoles,omitempty"`
	assignment   crossSpaceNodeSyncAssignment
}

type CrossSpaceNodeSyncGrant struct {
	Revision int64                         `json:"revision"`
	Enabled  bool                          `json:"enabled"`
	Current  bool                          `json:"current"`
	Nodes    []CrossSpaceNodeSyncGrantNode `json:"nodes,omitempty"`
	scopes   []crossSpaceNodeSyncGrantScope
}

type crossSpaceNodeSyncGrantScope struct {
	CrossSpaceNodeSyncGrantNode
	Assignment crossSpaceNodeSyncAssignment `json:"assignment"`
}

// Labels may change without requiring consent. Roles and their cardinality may not.
type crossSpaceNodeSyncAssignment struct {
	Mode      string                             `json:"mode"`
	Roles     []crossSpaceNodeSyncAssignmentRole `json:"roles,omitempty"`
	Milestone bool                               `json:"milestone,omitempty"`
}

type crossSpaceNodeSyncAssignmentRole struct {
	ID       string `json:"id"`
	Multiple bool   `json:"multiple,omitempty"`
}

type CrossSpaceNodeSyncRules struct {
	Revision      int64                    `json:"revision"`
	GrantRevision int64                    `json:"grantRevision"`
	Enabled       bool                     `json:"enabled"`
	Rules         []CrossSpaceNodeSyncRule `json:"rules,omitempty"`
}

type CrossSpaceNodeSyncDirection struct {
	Direction          string                          `json:"direction"`
	SourceSpaceID      string                          `json:"sourceSpaceId"`
	TargetSpaceID      string                          `json:"targetSpaceId"`
	DefinitionRevision int64                           `json:"definitionRevision"`
	Grant              CrossSpaceNodeSyncGrant         `json:"grant"`
	Rule               CrossSpaceNodeSyncRules         `json:"rule"`
	Effective          bool                            `json:"effective"`
	SourceNodes        []CrossSpaceNodeSyncCatalogNode `json:"sourceNodes,omitempty"`
	TargetNodes        []CrossSpaceNodeSyncCatalogNode `json:"targetNodes,omitempty"`
}

func (s *Store) ListCrossSpaceNodeSync(ctx context.Context, actor Principal, spaceID, relationID string) ([]CrossSpaceNodeSyncDirection, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	relation, err := crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, false)
	if err != nil {
		return nil, err
	}
	states, err := loadCrossSpaceNodeSyncDirections(ctx, tx, actor.TenantID, relation.ID)
	if err != nil {
		return nil, err
	}
	result := make([]CrossSpaceNodeSyncDirection, 0, 2)
	for _, direction := range []string{CrossSpaceSyncSourceToTarget, CrossSpaceSyncTargetToSource} {
		state := states[direction]
		state.Direction = direction
		state, err = projectCrossSpaceNodeSync(ctx, tx, actor.TenantID, spaceID, relation, state)
		if err != nil {
			return nil, err
		}
		result = append(result, state)
	}
	return result, tx.Commit()
}

func (s *Store) SetCrossSpaceNodeSyncGrant(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceNodeSyncGrantInput) (CrossSpaceNodeSyncDirection, error) {
	if input.ExpectedRevision < 0 || input.ExpectedDefinitionRevision < 0 {
		return CrossSpaceNodeSyncDirection{}, invalid("invalid_revision", "请提供有效的节点同步授权修订号")
	}
	return s.changeCrossSpaceNodeSync(ctx, actor, spaceID, relationID, direction, true,
		func(relation CrossSpaceRelation, source, _ CrossSpaceRelationEndpoint, state *CrossSpaceNodeSyncDirection, tx *sql.Tx) (bool, error) {
			if state.Grant.Revision != input.ExpectedRevision {
				return false, staleCrossSpaceNodeSyncGrant()
			}
			next := state.Grant
			next.Enabled = input.Enabled
			if next.Enabled {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceSyncRelationInactive()
				}
				catalog, err := loadCrossSpaceNodeSyncCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				if input.ExpectedDefinitionRevision != catalog.revision {
					return false, staleCrossSpaceNodeSyncDefinition()
				}
				next.scopes, err = resolveCrossSpaceNodeSyncGrant(input.Nodes, catalog)
				if err != nil {
					return false, err
				}
			}
			if next.Enabled == state.Grant.Enabled && reflect.DeepEqual(next.scopes, state.Grant.scopes) {
				return false, nil
			}
			next.Revision++
			state.Grant = next
			return true, nil
		})
}

func (s *Store) SetCrossSpaceNodeSyncRules(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceNodeSyncRulesInput) (CrossSpaceNodeSyncDirection, error) {
	if input.ExpectedRevision < 0 || input.ExpectedGrantRevision < 0 || input.ExpectedDefinitionRevision < 0 {
		return CrossSpaceNodeSyncDirection{}, invalid("invalid_revision", "请提供有效的节点同步规则和授权修订号")
	}
	return s.changeCrossSpaceNodeSync(ctx, actor, spaceID, relationID, direction, false,
		func(relation CrossSpaceRelation, source, target CrossSpaceRelationEndpoint, state *CrossSpaceNodeSyncDirection, tx *sql.Tx) (bool, error) {
			if state.Rule.Revision != input.ExpectedRevision {
				return false, conflict("stale_cross_space_node_sync_rule_revision", "节点同步规则已更新，请刷新后重试")
			}
			next := state.Rule
			next.Enabled = input.Enabled
			if input.Rules != nil {
				var err error
				next.Rules, err = normalizeCrossSpaceNodeSyncRules(input.Rules, state.Rule.Rules)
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
				sourceCatalog, err := loadCrossSpaceNodeSyncCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				if !crossSpaceNodeSyncGrantCurrent(state.Grant, sourceCatalog) {
					return false, conflict("cross_space_node_sync_grant_unavailable", "对端尚未提供有效的节点同步授权")
				}
				targetCatalog, err := loadCrossSpaceNodeSyncCatalog(ctx, tx, actor.TenantID, target)
				if err != nil {
					return false, err
				}
				if input.ExpectedDefinitionRevision != targetCatalog.revision {
					return false, staleCrossSpaceNodeSyncDefinition()
				}
				if next.Enabled && len(next.Rules) == 0 {
					return false, invalidCrossSpaceNodeSyncRules()
				}
				if input.Rules != nil {
					for i := range next.Rules {
						assignment, allowed := crossSpaceNodeSyncRuleTarget(next.Rules[i], state.Grant, targetCatalog)
						if !allowed {
							return false, invalidCrossSpaceNodeSyncRules()
						}
						next.Rules[i].targetAssignment = assignment
					}
				} else if !crossSpaceNodeSyncRulesAllowed(next.Rules, state.Grant, targetCatalog) {
					return false, invalidCrossSpaceNodeSyncRules()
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
	return conflict("stale_cross_space_node_sync_definition_revision", "当前空间的工作流定义已发布新版，请刷新后确认节点同步配置")
}

type crossSpaceNodeSyncChange func(CrossSpaceRelation, CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint, *CrossSpaceNodeSyncDirection, *sql.Tx) (bool, error)

func (s *Store) changeCrossSpaceNodeSync(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	grant bool, change crossSpaceNodeSyncChange) (CrossSpaceNodeSyncDirection, error) {
	if direction != CrossSpaceSyncSourceToTarget && direction != CrossSpaceSyncTargetToSource {
		return CrossSpaceNodeSyncDirection{}, invalid("invalid_cross_space_node_sync_direction", "请选择跨空间节点同步方向")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CrossSpaceNodeSyncDirection{}, err
	}
	defer tx.Rollback()
	relation, err := crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, true)
	if err != nil {
		return CrossSpaceNodeSyncDirection{}, err
	}
	source, target := crossSpaceSyncEndpoints(relation, direction)
	if (grant && source.SpaceID != spaceID) || (!grant && target.SpaceID != spaceID) {
		return CrossSpaceNodeSyncDirection{}, &Error{Code: "cross_space_node_sync_side_forbidden", Message: "当前空间无权修改此节点同步方向的配置", Status: 403}
	}
	states, err := loadCrossSpaceNodeSyncDirections(ctx, tx, actor.TenantID, relation.ID)
	if err != nil {
		return CrossSpaceNodeSyncDirection{}, err
	}
	state := states[direction]
	state.Direction = direction
	changed, err := change(relation, source, target, &state, tx)
	if err != nil {
		return CrossSpaceNodeSyncDirection{}, err
	}
	if changed {
		if err := persistCrossSpaceNodeSyncDirection(ctx, tx, actor.TenantID, relation.ID, state); err != nil {
			return CrossSpaceNodeSyncDirection{}, err
		}
		if err := auditCrossSpaceNodeSyncChange(ctx, tx, actor, spaceID, relation, state, grant); err != nil {
			return CrossSpaceNodeSyncDirection{}, err
		}
	}
	result, err := projectCrossSpaceNodeSync(ctx, tx, actor.TenantID, spaceID, relation, state)
	if err != nil {
		return CrossSpaceNodeSyncDirection{}, err
	}
	return result, tx.Commit()
}

func projectCrossSpaceNodeSync(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	relation CrossSpaceRelation, state CrossSpaceNodeSyncDirection) (CrossSpaceNodeSyncDirection, error) {
	source, target := crossSpaceSyncEndpoints(relation, state.Direction)
	state.SourceSpaceID, state.TargetSpaceID = source.SpaceID, target.SpaceID
	var sourceCatalog, targetCatalog crossSpaceNodeSyncCatalog
	active := relation.State == crossSpaceRelationActive
	var err error
	if spaceID == source.SpaceID || (active && state.Grant.Enabled) {
		sourceCatalog, err = loadCrossSpaceNodeSyncCatalog(ctx, tx, tenantID, source)
		if err != nil {
			return CrossSpaceNodeSyncDirection{}, err
		}
	}
	if spaceID == target.SpaceID || (active && state.Rule.Enabled) {
		targetCatalog, err = loadCrossSpaceNodeSyncCatalog(ctx, tx, tenantID, target)
		if err != nil {
			return CrossSpaceNodeSyncDirection{}, err
		}
	}
	state.DefinitionRevision = targetCatalog.revision
	if spaceID == source.SpaceID {
		state.DefinitionRevision = sourceCatalog.revision
	}
	if !active {
		sourceCatalog, targetCatalog = crossSpaceNodeSyncCatalog{}, crossSpaceNodeSyncCatalog{}
	}
	state.Grant.Current = crossSpaceNodeSyncGrantCurrent(state.Grant, sourceCatalog)
	state.Effective = state.Grant.Current && state.Rule.Enabled && state.Rule.GrantRevision == state.Grant.Revision &&
		len(state.Rule.Rules) != 0 && crossSpaceNodeSyncRulesAllowed(state.Rule.Rules, state.Grant, targetCatalog)
	if spaceID == source.SpaceID {
		state.SourceNodes = sourceCatalog.sourceNodes()
		state.Grant.Nodes = crossSpaceNodeSyncGrantNodes(state.Grant.scopes)
		state.Rule.Rules = nil
	} else {
		state.TargetNodes = targetCatalog.nodes
		if state.Grant.Current {
			state.Grant.Nodes = crossSpaceNodeSyncGrantNodes(state.Grant.scopes)
			for _, scope := range state.Grant.scopes {
				node := sourceCatalog.byRef[scope.CrossSpaceNodeSyncNodeRef]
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
	state.Grant.scopes = nil
	return state, nil
}

func crossSpaceNodeSyncGrantNodes(scopes []crossSpaceNodeSyncGrantScope) []CrossSpaceNodeSyncGrantNode {
	var result []CrossSpaceNodeSyncGrantNode
	for _, scope := range scopes {
		result = append(result, scope.CrossSpaceNodeSyncGrantNode)
	}
	return result
}
