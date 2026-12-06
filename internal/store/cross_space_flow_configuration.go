package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"ones.local/backend/internal/crossspacekit"
)

const (
	CrossSpaceFlowStatusTransition = crossspacekit.CrossSpaceFlowStatusTransition
	CrossSpaceFlowNodeActivated    = crossspacekit.CrossSpaceFlowNodeActivated
	CrossSpaceFlowNodeCompleted    = crossspacekit.CrossSpaceFlowNodeCompleted
	CrossSpaceFlowPrerequisite     = crossspacekit.CrossSpaceFlowPrerequisite
)

type (
	CrossSpaceFlowItem       = crossspacekit.CrossSpaceFlowItem
	CrossSpaceFlowWorkflow   = crossspacekit.CrossSpaceFlowWorkflow
	CrossSpaceFlowSource     = crossspacekit.CrossSpaceFlowSource
	CrossSpaceFlowTarget     = crossspacekit.CrossSpaceFlowTarget
	CrossSpaceFlowRule       = crossspacekit.CrossSpaceFlowRule
	CrossSpaceFlowGrantInput = crossspacekit.CrossSpaceFlowGrantInput
	CrossSpaceFlowRulesInput = crossspacekit.CrossSpaceFlowRulesInput
	CrossSpaceFlowGrant      = crossspacekit.CrossSpaceFlowGrant
	CrossSpaceFlowRules      = crossspacekit.CrossSpaceFlowRules
	CrossSpaceFlowDirection  = crossspacekit.CrossSpaceFlowDirection
	CrossSpaceFlowTransition = crossspacekit.CrossSpaceFlowTransition
)

func (s *Store) ListCrossSpaceFlows(ctx context.Context, actor Principal, spaceID, relationID string) ([]CrossSpaceFlowDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return nil, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ListCrossSpaceFlows(ctx, crossSpaceActor(actor), spaceID, relationID)
}

func (s *Store) SetCrossSpaceFlowGrant(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceFlowGrantInput) (CrossSpaceFlowDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceFlowDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}

func (s *Store) SetCrossSpaceFlowRules(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceFlowRulesInput) (CrossSpaceFlowDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceFlowDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceFlowRules(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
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
