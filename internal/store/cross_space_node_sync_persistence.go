package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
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
		if err := json.Unmarshal(grants, &state.Grant.scopes); err != nil {
			return state, err
		}
		var stored []crossSpaceNodeSyncStoredRule
		if err := json.Unmarshal(rules, &stored); err != nil {
			return state, err
		}
		for _, rule := range stored {
			rule.CrossSpaceNodeSyncRule.targetAssignment = rule.TargetAssignment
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

func persistCrossSpaceNodeSyncDirection(ctx context.Context, tx *sql.Tx, tenantID, relationID string, state CrossSpaceNodeSyncDirection) error {
	grants, err := json.Marshal(spaceList(state.Grant.scopes))
	if err != nil {
		return err
	}
	stored := make([]crossSpaceNodeSyncStoredRule, 0, len(state.Rule.Rules))
	for _, rule := range state.Rule.Rules {
		stored = append(stored, crossSpaceNodeSyncStoredRule{CrossSpaceNodeSyncRule: rule, TargetAssignment: rule.targetAssignment})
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

func auditCrossSpaceNodeSyncChange(ctx context.Context, tx *sql.Tx, actor Principal, initiator string, relation CrossSpaceRelation,
	state CrossSpaceNodeSyncDirection, grant bool) error {
	eventType, resourceType := "space.cross_space_node_sync_rules_updated", "cross_space_node_sync_rule"
	revision, enabled := state.Rule.Revision, state.Rule.Enabled
	if grant {
		eventType, resourceType = "space.cross_space_node_sync_grant_updated", "cross_space_node_sync_grant"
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
