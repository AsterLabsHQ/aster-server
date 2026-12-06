package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

type crossSpaceNodeSyncStoredRule struct {
	CrossSpaceNodeSyncRule
	TargetAssignment crossSpaceNodeSyncAssignment `json:"targetAssignment"`
}

func loadCrossSpaceNodeSyncDirections(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (map[string]CrossSpaceNodeSyncDirection, error) {
	rows, err := queryRows(ctx, tx, func(row scanner) (CrossSpaceNodeSyncDirection, error) {
		var state CrossSpaceNodeSyncDirection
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
	}, `SELECT direction, grant_revision, grant_enabled, grant_nodes, rule_revision, rule_grant_revision, rule_enabled, rules
		FROM cross_space_node_sync_directions WHERE (tenant_id, relation_id) = ($1, $2)`, tenantID, relationID)
	if err != nil {
		return nil, err
	}
	return indexBy(rows, func(row CrossSpaceNodeSyncDirection) string { return row.Direction }), nil
}
