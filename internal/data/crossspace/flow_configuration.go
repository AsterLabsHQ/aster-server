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
	CrossSpaceFlowStatusTransition = crossspacemodel.CrossSpaceFlowStatusTransition
	CrossSpaceFlowNodeActivated    = crossspacemodel.CrossSpaceFlowNodeActivated
	CrossSpaceFlowNodeCompleted    = crossspacemodel.CrossSpaceFlowNodeCompleted
	CrossSpaceFlowPrerequisite     = crossspacemodel.CrossSpaceFlowPrerequisite
)

type (
	CrossSpaceFlowItem       = crossspacemodel.CrossSpaceFlowItem
	CrossSpaceFlowWorkflow   = crossspacemodel.CrossSpaceFlowWorkflow
	CrossSpaceFlowSource     = crossspacemodel.CrossSpaceFlowSource
	CrossSpaceFlowTarget     = crossspacemodel.CrossSpaceFlowTarget
	CrossSpaceFlowRule       = crossspacemodel.CrossSpaceFlowRule
	CrossSpaceFlowGrant      = crossspacemodel.CrossSpaceFlowGrant
	CrossSpaceFlowRules      = crossspacemodel.CrossSpaceFlowRules
	CrossSpaceFlowTransition = crossspacemodel.CrossSpaceFlowTransition
)

func (s *Service) ListCrossSpaceFlows(ctx context.Context, actor actor, spaceID, relationID string) ([]crossspacebiz.CrossSpaceFlowDirection, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	relation, err := s.crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, false)
	if err != nil {
		return nil, err
	}
	states, err := loadCrossSpaceFlowDirections(ctx, tx, actor.TenantID, relation.ID)
	if err != nil {
		return nil, err
	}
	result := make([]crossspacebiz.CrossSpaceFlowDirection, 0, 2)
	for _, direction := range []string{CrossSpaceSyncSourceToTarget, CrossSpaceSyncTargetToSource} {
		state, err := s.projectCrossSpaceFlowDirection(ctx, tx, actor.TenantID, spaceID, relation, direction, states[direction])
		if err != nil {
			return nil, err
		}
		result = append(result, state)
	}
	return result, tx.Commit()
}

func (s *Service) SetCrossSpaceFlowGrant(ctx context.Context, actor actor, spaceID, relationID, direction string,
	input crossspacebiz.CrossSpaceFlowGrantInput) (crossspacebiz.CrossSpaceFlowDirection, error) {
	if input.ExpectedRevision < 0 {
		return crossspacebiz.CrossSpaceFlowDirection{}, invalid("invalid_revision", "请提供有效的流程联动授权修订号")
	}
	return s.changeCrossSpaceFlow(ctx, actor, spaceID, relationID, direction, true,
		func(ctx context.Context, tx *sql.Tx, relation crossspacebiz.CrossSpaceRelation, source, _ CrossSpaceRelationEndpoint, state *crossspacebiz.CrossSpaceFlowDirection) (bool, error) {
			if state.Grant.Revision != input.ExpectedRevision {
				return false, staleCrossSpaceFlowGrant()
			}
			next := state.Grant
			next.Enabled = input.Enabled
			if input.Enabled {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceFlowRelationInactive()
				}
				catalog, err := s.collaborators.Sync.LoadFlowCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				next.WorkflowIDs, next.Workflows, err = crossspacemodel.ResolveCrossSpaceFlowGrant(input.WorkflowIDs, catalog)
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

func (s *Service) SetCrossSpaceFlowRules(ctx context.Context, actor actor, spaceID, relationID, direction string,
	input crossspacebiz.CrossSpaceFlowRulesInput) (crossspacebiz.CrossSpaceFlowDirection, error) {
	if input.ExpectedRevision < 0 || input.ExpectedGrantRevision < 0 {
		return crossspacebiz.CrossSpaceFlowDirection{}, invalid("invalid_revision", "请提供有效的流程联动规则和授权修订号")
	}
	return s.changeCrossSpaceFlow(ctx, actor, spaceID, relationID, direction, false,
		func(ctx context.Context, tx *sql.Tx, relation crossspacebiz.CrossSpaceRelation, source, target CrossSpaceRelationEndpoint, state *crossspacebiz.CrossSpaceFlowDirection) (bool, error) {
			if state.Rule.Revision != input.ExpectedRevision {
				return false, conflict("stale_cross_space_flow_rule_revision", "流程联动规则已更新，请刷新后重试")
			}
			next := state.Rule
			next.Enabled = input.Enabled
			if input.Rules != nil {
				var err error
				next.Rules, err = crossspacemodel.NormalizeCrossSpaceFlowRules(input.Rules, state.Rule.Rules)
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
				sourceCatalog, err := s.collaborators.Sync.LoadFlowCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				if !crossspacemodel.CrossSpaceFlowGrantCurrent(state.Grant, sourceCatalog) {
					return false, conflict("cross_space_flow_grant_unavailable", "对端尚未提供有效的流程联动授权")
				}
				targetCatalog, err := s.collaborators.Sync.LoadFlowCatalog(ctx, tx, actor.TenantID, target)
				if err != nil {
					return false, err
				}
				if next.Enabled && len(next.Rules) == 0 {
					return false, crossspacemodel.InvalidCrossSpaceFlowRules()
				}
				for _, rule := range next.Rules {
					if !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(rule, state.Grant.Workflows) || !crossspacemodel.CrossSpaceFlowRuleTargetAllowed(rule, targetCatalog) {
						return false, crossspacemodel.InvalidCrossSpaceFlowRules()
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

type crossSpaceFlowChange func(context.Context, *sql.Tx, crossspacebiz.CrossSpaceRelation, CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint, *crossspacebiz.CrossSpaceFlowDirection) (bool, error)

func (s *Service) changeCrossSpaceFlow(ctx context.Context, actor actor, spaceID, relationID, direction string,
	grant bool, change crossSpaceFlowChange) (crossspacebiz.CrossSpaceFlowDirection, error) {
	if direction != CrossSpaceSyncSourceToTarget && direction != CrossSpaceSyncTargetToSource {
		return crossspacebiz.CrossSpaceFlowDirection{}, invalid("invalid_cross_space_flow_direction", "请选择跨空间流程联动方向")
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return crossspacebiz.CrossSpaceFlowDirection{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	relation, err := s.crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, true)
	if err != nil {
		return crossspacebiz.CrossSpaceFlowDirection{}, err
	}
	source, target := crossSpaceSyncEndpoints(relation, direction)
	if (grant && source.SpaceID != spaceID) || (!grant && target.SpaceID != spaceID) {
		return crossspacebiz.CrossSpaceFlowDirection{}, errs.Forbidden("cross_space_flow_side_forbidden", "当前空间无权修改此联动方向的配置")
	}
	states, err := loadCrossSpaceFlowDirections(ctx, tx, actor.TenantID, relationID)
	if err != nil {
		return crossspacebiz.CrossSpaceFlowDirection{}, err
	}
	state := states[direction]
	state.Direction = direction
	changed, err := change(ctx, tx, relation, source, target, &state)
	if err != nil {
		return crossspacebiz.CrossSpaceFlowDirection{}, err
	}
	if changed {
		if err := persistCrossSpaceFlowDirection(ctx, tx, actor.TenantID, relation.ID, state); err != nil {
			return crossspacebiz.CrossSpaceFlowDirection{}, err
		}
		if err := s.auditCrossSpaceFlowChange(ctx, tx, actor, spaceID, relation, state, grant); err != nil {
			return crossspacebiz.CrossSpaceFlowDirection{}, err
		}
	}
	result, err := s.projectCrossSpaceFlowDirection(ctx, tx, actor.TenantID, spaceID, relation, direction, state)
	if err != nil {
		return crossspacebiz.CrossSpaceFlowDirection{}, err
	}
	return result, transaction.Commit()
}

func (s *Service) projectCrossSpaceFlowDirection(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	relation crossspacebiz.CrossSpaceRelation, direction string, state crossspacebiz.CrossSpaceFlowDirection) (crossspacebiz.CrossSpaceFlowDirection, error) {
	source, target := crossSpaceSyncEndpoints(relation, direction)
	state.Direction, state.SourceSpaceID, state.TargetSpaceID = direction, source.SpaceID, target.SpaceID
	var sourceCatalog, targetCatalog crossspacemodel.FlowCatalog
	if relation.State == crossSpaceRelationActive {
		var err error
		if state.Grant.Enabled || spaceID == source.SpaceID {
			sourceCatalog, err = s.collaborators.Sync.LoadFlowCatalog(ctx, tx, tenantID, source)
			if err != nil {
				return crossspacebiz.CrossSpaceFlowDirection{}, err
			}
		}
		if state.Rule.Enabled || spaceID == target.SpaceID {
			targetCatalog, err = s.collaborators.Sync.LoadFlowCatalog(ctx, tx, tenantID, target)
			if err != nil {
				return crossspacebiz.CrossSpaceFlowDirection{}, err
			}
		}
	}
	state.Grant.Current = crossspacemodel.CrossSpaceFlowGrantCurrent(state.Grant, sourceCatalog)
	state.Effective = state.Grant.Current && state.Rule.Enabled && state.Rule.GrantRevision == state.Grant.Revision &&
		slices.ContainsFunc(state.Rule.Rules, func(rule CrossSpaceFlowRule) bool {
			return crossspacemodel.CrossSpaceFlowRuleSourceAllowed(rule, state.Grant.Workflows) && crossspacemodel.CrossSpaceFlowRuleTargetAllowed(rule, targetCatalog)
		})
	if spaceID == source.SpaceID {
		state.SourceWorkflows = sourceCatalog.Workflows
		state.Rule.Rules = nil
		state.Grant.WorkflowIDs = slices.DeleteFunc(slices.Clone(state.Grant.WorkflowIDs), func(id string) bool {
			return !slices.ContainsFunc(sourceCatalog.Workflows, func(workflow CrossSpaceFlowWorkflow) bool { return workflow.ID == id })
		})
	} else {
		state.TargetWorkflows = targetCatalog.TargetWorkflows
		state.PrerequisiteTargetWorkflows = targetCatalog.PrerequisiteTargetWorkflows
		if state.Grant.Current {
			state.SourceWorkflows = state.Grant.Workflows
			state.Rule.Rules = slices.DeleteFunc(slices.Clone(state.Rule.Rules), func(rule CrossSpaceFlowRule) bool {
				return !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(rule, state.Grant.Workflows)
			})
		} else {
			state.Grant.WorkflowIDs = nil
			state.Rule.Rules = nil
		}
	}
	state.Grant.Workflows = nil
	return state, nil
}

func loadCrossSpaceFlowDirections(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (map[string]crossspacebiz.CrossSpaceFlowDirection, error) {
	rows, err := tx.QueryContext(ctx, `SELECT direction, grant_revision, grant_enabled, to_jsonb(grant_workflow_ids), grant_workflows,
		rule_revision, rule_grant_revision, rule_enabled, rules FROM cross_space_flow_directions
		WHERE (tenant_id, relation_id) = ($1, $2)`, tenantID, relationID)
	if err != nil {
		return nil, err
	}
	directions, err := platformdb.ScanRows(rows, func(row scanner) (crossspacebiz.CrossSpaceFlowDirection, error) {
		var state crossspacebiz.CrossSpaceFlowDirection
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
	})
	if err != nil {
		return nil, err
	}
	return indexDirectionRows(directions, func(row crossspacebiz.CrossSpaceFlowDirection) string { return row.Direction }), nil
}

func persistCrossSpaceFlowDirection(ctx context.Context, tx *sql.Tx, tenantID, relationID string, state crossspacebiz.CrossSpaceFlowDirection) error {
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

func (s *Service) auditCrossSpaceFlowChange(ctx context.Context, tx *sql.Tx, actor actor, initiator string, relation crossspacebiz.CrossSpaceRelation,
	state crossspacebiz.CrossSpaceFlowDirection, grant bool) error {
	eventType, resourceType := "project.cross_space_flow_rules_updated", "cross_space_flow_rule"
	revision, enabled := state.Rule.Revision, state.Rule.Enabled
	if grant {
		eventType, resourceType = "project.cross_space_flow_grant_updated", "cross_space_flow_grant"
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
