package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"ones.local/backend/internal/crossspacekit"
)

const (
	CrossSpaceSyncSourceToTarget = crossspacekit.CrossSpaceSyncSourceToTarget
	CrossSpaceSyncTargetToSource = crossspacekit.CrossSpaceSyncTargetToSource
)

type (
	CrossSpaceSyncField        = crossspacekit.CrossSpaceSyncField
	CrossSpaceSyncWorkflow     = crossspacekit.CrossSpaceSyncWorkflow
	CrossSpaceSyncFieldMapping = crossspacekit.CrossSpaceSyncFieldMapping
	CrossSpaceSyncGrantInput   = crossspacekit.CrossSpaceSyncGrantInput
	CrossSpaceSyncRuleInput    = crossspacekit.CrossSpaceSyncRuleInput
	CrossSpaceSyncGrant        = crossspacekit.CrossSpaceSyncGrant
	CrossSpaceSyncRule         = crossspacekit.CrossSpaceSyncRule
	CrossSpaceSyncDirection    = crossspacekit.CrossSpaceSyncDirection
	CrossSpaceSyncOption       = crossspacekit.CrossSpaceSyncOption
)

func (s *Store) ListCrossSpaceSync(ctx context.Context, actor Principal, spaceID, relationID string) ([]CrossSpaceSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return nil, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ListCrossSpaceSync(ctx, crossSpaceActor(actor), spaceID, relationID)
}

func (s *Store) SetCrossSpaceSyncGrant(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceSyncGrantInput) (CrossSpaceSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceSyncDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}

func (s *Store) SetCrossSpaceSyncRule(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceSyncRuleInput) (CrossSpaceSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceSyncDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceSyncRule(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}

func crossSpaceSyncRelation(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, relationID string, write bool) (CrossSpaceRelation, error) {
	if !configIdentifier.MatchString(spaceID) || !configIdentifier.MatchString(relationID) {
		return CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
			return CrossSpaceRelation{}, err
		}
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return CrossSpaceRelation{}, err
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, relationID, false)
	if err != nil {
		return CrossSpaceRelation{}, err
	}
	if relation.Source.SpaceID != spaceID && relation.Target.SpaceID != spaceID {
		return CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	endpoint := relation.Source
	if relation.Target.SpaceID == spaceID {
		endpoint = relation.Target
	}
	if write {
		if err := lockCrossSpaceDefinitionProjects(ctx, tx, actor.TenantID, relation.Source, relation.Target); err != nil {
			return CrossSpaceRelation{}, err
		}
		// Both space audit rows reference their spaces. Pair locking before the
		// relation also serializes approval, revocation, and publication changes.
		if err := lockSpacePair(ctx, tx, actor.TenantID, relation.Source.SpaceID, relation.Target.SpaceID, true); err != nil {
			return CrossSpaceRelation{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return CrossSpaceRelation{}, err
		}
	}
	if err := requireCrossSpaceEndpointProjectAdmin(ctx, tx, actor, endpoint); err != nil {
		return CrossSpaceRelation{}, err
	}
	if write {
		return loadCrossSpaceRelation(ctx, tx, actor.TenantID, relationID, true)
	}
	return relation, nil
}

func crossSpaceSyncEndpoints(relation CrossSpaceRelation, direction string) (CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint) {
	return crossspacekit.SyncEndpoints(relation, direction)
}

func loadCrossSpaceSyncDirections(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (map[string]CrossSpaceSyncDirection, error) {
	rows, err := queryRows(ctx, tx, func(row scanner) (CrossSpaceSyncDirection, error) {
		var state CrossSpaceSyncDirection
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
	}, `SELECT direction, grant_revision, grant_enabled, to_jsonb(grant_workflow_ids), grant_fields,
		rule_revision, rule_grant_revision, rule_enabled, rule_mappings FROM cross_space_sync_directions
		WHERE tenant_id = $1 AND relation_id = $2`, tenantID, relationID)
	if err != nil {
		return nil, err
	}
	return indexBy(rows, func(row CrossSpaceSyncDirection) string { return row.Direction }), nil
}
