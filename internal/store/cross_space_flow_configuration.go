package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"time"
)

const (
	CrossSpaceFlowStatusTransition = "status_transition"
	CrossSpaceFlowNodeActivated    = "node_activated"
	CrossSpaceFlowNodeCompleted    = "node_completed"
	CrossSpaceFlowPrerequisite     = "prerequisite"
)

type CrossSpaceFlowItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Automatic bool   `json:"automatic,omitempty"`
}

type CrossSpaceFlowWorkflow struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Statuses    []CrossSpaceFlowItem `json:"statuses,omitempty"`
	Transitions []WorkflowTransition `json:"transitions,omitempty"`
	Nodes       []CrossSpaceFlowItem `json:"nodes,omitempty"`
}

type CrossSpaceFlowSource struct {
	WorkflowID   string `json:"workflowId"`
	Kind         string `json:"kind"`
	FromStatusID string `json:"fromStatusId,omitempty"`
	ToStatusID   string `json:"toStatusId,omitempty"`
	NodeID       string `json:"nodeId,omitempty"`
}

type CrossSpaceFlowTarget struct {
	WorkflowID   string `json:"workflowId"`
	FromStatusID string `json:"fromStatusId,omitempty"`
	ToStatusID   string `json:"toStatusId,omitempty"`
	NodeID       string `json:"nodeId,omitempty"`
}

type CrossSpaceFlowRule struct {
	ID     string               `json:"id,omitempty"`
	Name   string               `json:"name"`
	Mode   string               `json:"mode,omitempty"`
	Source CrossSpaceFlowSource `json:"source"`
	Target CrossSpaceFlowTarget `json:"target"`
}

type CrossSpaceFlowGrantInput struct {
	ExpectedRevision int64    `json:"expectedRevision"`
	Enabled          bool     `json:"enabled"`
	WorkflowIDs      []string `json:"workflowIds"`
}

type CrossSpaceFlowRulesInput struct {
	ExpectedRevision      int64                `json:"expectedRevision"`
	ExpectedGrantRevision int64                `json:"expectedGrantRevision"`
	Enabled               bool                 `json:"enabled"`
	Rules                 []CrossSpaceFlowRule `json:"rules"`
}

type CrossSpaceFlowGrant struct {
	Revision    int64                    `json:"revision"`
	Enabled     bool                     `json:"enabled"`
	Current     bool                     `json:"current"`
	WorkflowIDs []string                 `json:"workflowIds,omitempty"`
	Workflows   []CrossSpaceFlowWorkflow `json:"-"`
}

type CrossSpaceFlowRules struct {
	Revision      int64                `json:"revision"`
	GrantRevision int64                `json:"grantRevision"`
	Enabled       bool                 `json:"enabled"`
	Rules         []CrossSpaceFlowRule `json:"rules,omitempty"`
}

type CrossSpaceFlowDirection struct {
	Direction                   string                   `json:"direction"`
	SourceSpaceID               string                   `json:"sourceSpaceId"`
	TargetSpaceID               string                   `json:"targetSpaceId"`
	Grant                       CrossSpaceFlowGrant      `json:"grant"`
	Rule                        CrossSpaceFlowRules      `json:"rule"`
	Effective                   bool                     `json:"effective"`
	SourceWorkflows             []CrossSpaceFlowWorkflow `json:"sourceWorkflows,omitempty"`
	TargetWorkflows             []CrossSpaceFlowWorkflow `json:"targetWorkflows,omitempty"`
	PrerequisiteTargetWorkflows []CrossSpaceFlowWorkflow `json:"prerequisiteTargetWorkflows,omitempty"`
}

func (s *Store) ListCrossSpaceFlows(ctx context.Context, actor Principal, spaceID, relationID string) ([]CrossSpaceFlowDirection, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	relation, err := crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, false)
	if err != nil {
		return nil, err
	}
	states, err := loadCrossSpaceFlowDirections(ctx, tx, actor.TenantID, relation.ID)
	if err != nil {
		return nil, err
	}
	result := make([]CrossSpaceFlowDirection, 0, 2)
	for _, direction := range []string{CrossSpaceSyncSourceToTarget, CrossSpaceSyncTargetToSource} {
		state, err := projectCrossSpaceFlowDirection(ctx, tx, actor.TenantID, spaceID, relation, direction, states[direction])
		if err != nil {
			return nil, err
		}
		result = append(result, state)
	}
	return result, tx.Commit()
}

func (s *Store) SetCrossSpaceFlowGrant(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceFlowGrantInput) (CrossSpaceFlowDirection, error) {
	if input.ExpectedRevision < 0 {
		return CrossSpaceFlowDirection{}, invalid("invalid_revision", "请提供有效的流程联动授权修订号")
	}
	return s.changeCrossSpaceFlow(ctx, actor, spaceID, relationID, direction, true,
		func(ctx context.Context, tx *sql.Tx, relation CrossSpaceRelation, source, _ CrossSpaceRelationEndpoint, state *CrossSpaceFlowDirection) (bool, error) {
			if state.Grant.Revision != input.ExpectedRevision {
				return false, staleCrossSpaceFlowGrant()
			}
			next := state.Grant
			next.Enabled = input.Enabled
			if input.Enabled {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceFlowRelationInactive()
				}
				catalog, err := loadCrossSpaceFlowCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				next.WorkflowIDs, next.Workflows, err = resolveCrossSpaceFlowGrant(input.WorkflowIDs, catalog)
				if err != nil {
					return false, err
				}
			}
			if reflect.DeepEqual(next, state.Grant) {
				return false, nil
			}
			next.Revision++
			state.Grant = next
			return true, nil
		})
}

func (s *Store) SetCrossSpaceFlowRules(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceFlowRulesInput) (CrossSpaceFlowDirection, error) {
	if input.ExpectedRevision < 0 || input.ExpectedGrantRevision < 0 {
		return CrossSpaceFlowDirection{}, invalid("invalid_revision", "请提供有效的流程联动规则和授权修订号")
	}
	return s.changeCrossSpaceFlow(ctx, actor, spaceID, relationID, direction, false,
		func(ctx context.Context, tx *sql.Tx, relation CrossSpaceRelation, source, target CrossSpaceRelationEndpoint, state *CrossSpaceFlowDirection) (bool, error) {
			if state.Rule.Revision != input.ExpectedRevision {
				return false, conflict("stale_cross_space_flow_rule_revision", "流程联动规则已更新，请刷新后重试")
			}
			next := state.Rule
			next.Enabled = input.Enabled
			if input.Rules != nil {
				var err error
				next.Rules, err = normalizeCrossSpaceFlowRules(input.Rules, state.Rule.Rules)
				if err != nil {
					return false, err
				}
			}
			// Disabling the saved rules is permitted even after authorization has ended.
			if next.Enabled || !reflect.DeepEqual(next.Rules, state.Rule.Rules) {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceFlowRelationInactive()
				}
				if state.Grant.Revision != input.ExpectedGrantRevision {
					return false, staleCrossSpaceFlowGrant()
				}
				sourceCatalog, err := loadCrossSpaceFlowCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				if !crossSpaceFlowGrantCurrent(state.Grant, sourceCatalog) {
					return false, conflict("cross_space_flow_grant_unavailable", "对端尚未提供有效的流程联动授权")
				}
				targetCatalog, err := loadCrossSpaceFlowCatalog(ctx, tx, actor.TenantID, target)
				if err != nil {
					return false, err
				}
				if next.Enabled && len(next.Rules) == 0 {
					return false, invalidCrossSpaceFlowRules()
				}
				for _, rule := range next.Rules {
					if !crossSpaceFlowRuleSourceAllowed(rule, state.Grant.Workflows) || !crossSpaceFlowRuleTargetAllowed(rule, targetCatalog) {
						return false, invalidCrossSpaceFlowRules()
					}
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

func staleCrossSpaceFlowGrant() error {
	return conflict("stale_cross_space_flow_grant_revision", "流程联动授权已更新，请刷新后重试")
}

func crossSpaceFlowRelationInactive() error {
	return conflict("cross_space_flow_relation_inactive", "跨空间关系尚未生效或已撤销")
}

type crossSpaceFlowChange func(context.Context, *sql.Tx, CrossSpaceRelation, CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint, *CrossSpaceFlowDirection) (bool, error)

func (s *Store) changeCrossSpaceFlow(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	grant bool, change crossSpaceFlowChange) (CrossSpaceFlowDirection, error) {
	if direction != CrossSpaceSyncSourceToTarget && direction != CrossSpaceSyncTargetToSource {
		return CrossSpaceFlowDirection{}, invalid("invalid_cross_space_flow_direction", "请选择跨空间流程联动方向")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CrossSpaceFlowDirection{}, err
	}
	defer tx.Rollback()
	relation, err := crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, true)
	if err != nil {
		return CrossSpaceFlowDirection{}, err
	}
	source, target := crossSpaceSyncEndpoints(relation, direction)
	if (grant && source.SpaceID != spaceID) || (!grant && target.SpaceID != spaceID) {
		return CrossSpaceFlowDirection{}, &Error{Code: "cross_space_flow_side_forbidden", Message: "当前空间无权修改此联动方向的配置", Status: 403}
	}
	states, err := loadCrossSpaceFlowDirections(ctx, tx, actor.TenantID, relationID)
	if err != nil {
		return CrossSpaceFlowDirection{}, err
	}
	state := states[direction]
	state.Direction = direction
	changed, err := change(ctx, tx, relation, source, target, &state)
	if err != nil {
		return CrossSpaceFlowDirection{}, err
	}
	if changed {
		if err := persistCrossSpaceFlowDirection(ctx, tx, actor.TenantID, relation.ID, state); err != nil {
			return CrossSpaceFlowDirection{}, err
		}
		if err := auditCrossSpaceFlowChange(ctx, tx, actor, spaceID, relation, state, grant); err != nil {
			return CrossSpaceFlowDirection{}, err
		}
	}
	result, err := projectCrossSpaceFlowDirection(ctx, tx, actor.TenantID, spaceID, relation, direction, state)
	if err != nil {
		return CrossSpaceFlowDirection{}, err
	}
	return result, tx.Commit()
}

func projectCrossSpaceFlowDirection(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	relation CrossSpaceRelation, direction string, state CrossSpaceFlowDirection) (CrossSpaceFlowDirection, error) {
	source, target := crossSpaceSyncEndpoints(relation, direction)
	state.Direction, state.SourceSpaceID, state.TargetSpaceID = direction, source.SpaceID, target.SpaceID
	var sourceCatalog, targetCatalog crossSpaceFlowCatalog
	if relation.State == crossSpaceRelationActive {
		var err error
		if state.Grant.Enabled || spaceID == source.SpaceID {
			sourceCatalog, err = loadCrossSpaceFlowCatalog(ctx, tx, tenantID, source)
			if err != nil {
				return CrossSpaceFlowDirection{}, err
			}
		}
		if state.Rule.Enabled || spaceID == target.SpaceID {
			targetCatalog, err = loadCrossSpaceFlowCatalog(ctx, tx, tenantID, target)
			if err != nil {
				return CrossSpaceFlowDirection{}, err
			}
		}
	}
	state.Grant.Current = crossSpaceFlowGrantCurrent(state.Grant, sourceCatalog)
	state.Effective = state.Grant.Current && state.Rule.Enabled && state.Rule.GrantRevision == state.Grant.Revision &&
		slices.ContainsFunc(state.Rule.Rules, func(rule CrossSpaceFlowRule) bool {
			return crossSpaceFlowRuleSourceAllowed(rule, state.Grant.Workflows) && crossSpaceFlowRuleTargetAllowed(rule, targetCatalog)
		})
	if spaceID == source.SpaceID {
		state.SourceWorkflows = sourceCatalog.workflows
		state.Rule.Rules = nil
		state.Grant.WorkflowIDs = slices.DeleteFunc(slices.Clone(state.Grant.WorkflowIDs), func(id string) bool {
			return !slices.ContainsFunc(sourceCatalog.workflows, func(workflow CrossSpaceFlowWorkflow) bool { return workflow.ID == id })
		})
	} else {
		state.TargetWorkflows = targetCatalog.targetWorkflows
		state.PrerequisiteTargetWorkflows = targetCatalog.prerequisiteTargetWorkflows
		if state.Grant.Current {
			state.SourceWorkflows = state.Grant.Workflows
			state.Rule.Rules = slices.DeleteFunc(slices.Clone(state.Rule.Rules), func(rule CrossSpaceFlowRule) bool {
				return !crossSpaceFlowRuleSourceAllowed(rule, state.Grant.Workflows)
			})
		} else {
			state.Grant.WorkflowIDs = nil
			state.Rule.Rules = nil
		}
	}
	state.Grant.Workflows = nil
	return state, nil
}

func loadCrossSpaceFlowDirections(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (map[string]CrossSpaceFlowDirection, error) {
	rows, err := queryRows(ctx, tx, func(row scanner) (CrossSpaceFlowDirection, error) {
		var state CrossSpaceFlowDirection
		var workflowIDs, workflows, rules []byte
		if err := row.Scan(&state.Direction, &state.Grant.Revision, &state.Grant.Enabled, &workflowIDs, &workflows,
			&state.Rule.Revision, &state.Rule.GrantRevision, &state.Rule.Enabled, &rules); err != nil {
			return state, err
		}
		if err := json.Unmarshal(workflowIDs, &state.Grant.WorkflowIDs); err != nil {
			return state, err
		}
		if err := json.Unmarshal(workflows, &state.Grant.Workflows); err != nil {
			return state, err
		}
		if err := json.Unmarshal(rules, &state.Rule.Rules); err != nil {
			return state, err
		}
		// JSON uses empty arrays on disk; command equality uses nil for an empty list.
		if len(state.Grant.WorkflowIDs) == 0 {
			state.Grant.WorkflowIDs = nil
		}
		if len(state.Grant.Workflows) == 0 {
			state.Grant.Workflows = nil
		}
		if len(state.Rule.Rules) == 0 {
			state.Rule.Rules = nil
		}
		return state, nil
	}, `SELECT direction, grant_revision, grant_enabled, to_jsonb(grant_workflow_ids), grant_workflows,
		rule_revision, rule_grant_revision, rule_enabled, rules FROM cross_space_flow_directions
		WHERE (tenant_id, relation_id) = ($1, $2)`, tenantID, relationID)
	if err != nil {
		return nil, err
	}
	return indexBy(rows, func(row CrossSpaceFlowDirection) string { return row.Direction }), nil
}

func persistCrossSpaceFlowDirection(ctx context.Context, tx *sql.Tx, tenantID, relationID string, state CrossSpaceFlowDirection) error {
	workflows, err := json.Marshal(append([]CrossSpaceFlowWorkflow{}, state.Grant.Workflows...))
	if err != nil {
		return err
	}
	rules, err := json.Marshal(append([]CrossSpaceFlowRule{}, state.Rule.Rules...))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_space_flow_directions (tenant_id, relation_id, direction,
		grant_revision, grant_enabled, grant_workflow_ids, grant_workflows, rule_revision, rule_grant_revision, rule_enabled, rules)
		VALUES ($1,$2,$3,$4,$5,COALESCE($6::text[], '{}'),$7::jsonb,$8,$9,$10,$11::jsonb)
		ON CONFLICT (tenant_id, relation_id, direction) DO UPDATE SET grant_revision = excluded.grant_revision,
		grant_enabled = excluded.grant_enabled, grant_workflow_ids = excluded.grant_workflow_ids, grant_workflows = excluded.grant_workflows,
		rule_revision = excluded.rule_revision, rule_grant_revision = excluded.rule_grant_revision, rule_enabled = excluded.rule_enabled, rules = excluded.rules`,
		tenantID, relationID, state.Direction, state.Grant.Revision, state.Grant.Enabled, state.Grant.WorkflowIDs, string(workflows),
		state.Rule.Revision, state.Rule.GrantRevision, state.Rule.Enabled, string(rules))
	return err
}

func auditCrossSpaceFlowChange(ctx context.Context, tx *sql.Tx, actor Principal, initiator string, relation CrossSpaceRelation,
	state CrossSpaceFlowDirection, grant bool) error {
	eventType, resourceType := "space.cross_space_flow_rules_updated", "cross_space_flow_rule"
	revision, enabled := state.Rule.Revision, state.Rule.Enabled
	if grant {
		eventType, resourceType = "space.cross_space_flow_grant_updated", "cross_space_flow_grant"
		revision, enabled = state.Grant.Revision, state.Grant.Enabled
	}
	resource := eventResource{Type: resourceType, ID: relation.ID, Revision: revision}
	occurredAt := time.Now().UTC()
	for _, spaceID := range []string{relation.Source.SpaceID, relation.Target.SpaceID} {
		metadata := map[string]any{"relationId": relation.ID, "direction": state.Direction, "revision": revision,
			"enabled": enabled, "initiatedHere": spaceID == initiator}
		if err := appendSpaceConfigEvent(ctx, tx, actor, spaceID, eventType, resource, nil, occurredAt, metadata, metadata); err != nil {
			return err
		}
	}
	return nil
}
