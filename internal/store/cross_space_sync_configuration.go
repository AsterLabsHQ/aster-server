package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"time"
)

const (
	CrossSpaceSyncSourceToTarget = "source_to_target"
	CrossSpaceSyncTargetToSource = "target_to_source"
)

type CrossSpaceSyncField struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Options []Option `json:"options,omitempty"`
}

type CrossSpaceSyncWorkflow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type CrossSpaceSyncFieldMapping struct {
	SourceFieldID string            `json:"sourceFieldId"`
	TargetFieldID string            `json:"targetFieldId"`
	Options       map[string]string `json:"options,omitempty"`
}

type CrossSpaceSyncGrantInput struct {
	ExpectedRevision int64    `json:"expectedRevision"`
	Enabled          bool     `json:"enabled"`
	WorkflowIDs      []string `json:"workflowIds"`
	FieldIDs         []string `json:"fieldIds"`
}

type CrossSpaceSyncRuleInput struct {
	ExpectedRevision      int64                        `json:"expectedRevision"`
	ExpectedGrantRevision int64                        `json:"expectedGrantRevision"`
	Enabled               bool                         `json:"enabled"`
	Mappings              []CrossSpaceSyncFieldMapping `json:"mappings"`
}

type CrossSpaceSyncGrant struct {
	Revision    int64                 `json:"revision"`
	Enabled     bool                  `json:"enabled"`
	Current     bool                  `json:"current"`
	WorkflowIDs []string              `json:"workflowIds,omitempty"`
	Fields      []CrossSpaceSyncField `json:"fields,omitempty"`
}

type CrossSpaceSyncRule struct {
	Revision      int64                        `json:"revision"`
	GrantRevision int64                        `json:"grantRevision"`
	Enabled       bool                         `json:"enabled"`
	Mappings      []CrossSpaceSyncFieldMapping `json:"mappings,omitempty"`
}

type CrossSpaceSyncDirection struct {
	Direction       string                   `json:"direction"`
	SourceSpaceID   string                   `json:"sourceSpaceId"`
	TargetSpaceID   string                   `json:"targetSpaceId"`
	Grant           CrossSpaceSyncGrant      `json:"grant"`
	Rule            CrossSpaceSyncRule       `json:"rule"`
	Effective       bool                     `json:"effective"`
	SourceFields    []CrossSpaceSyncField    `json:"sourceFields,omitempty"`
	SourceWorkflows []CrossSpaceSyncWorkflow `json:"sourceWorkflows,omitempty"`
	TargetFields    []CrossSpaceSyncField    `json:"targetFields,omitempty"`
}

func (s *Store) ListCrossSpaceSync(ctx context.Context, actor Principal, spaceID, relationID string) ([]CrossSpaceSyncDirection, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	relation, err := crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, false)
	if err != nil {
		return nil, err
	}
	states, err := loadCrossSpaceSyncDirections(ctx, tx, actor.TenantID, relationID)
	if err != nil {
		return nil, err
	}
	result := make([]CrossSpaceSyncDirection, 0, 2)
	for _, direction := range []string{CrossSpaceSyncSourceToTarget, CrossSpaceSyncTargetToSource} {
		state, err := projectCrossSpaceSyncDirection(ctx, tx, actor.TenantID, spaceID, relation, direction, states[direction])
		if err != nil {
			return nil, err
		}
		result = append(result, state)
	}
	return result, tx.Commit()
}

func (s *Store) SetCrossSpaceSyncGrant(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceSyncGrantInput) (CrossSpaceSyncDirection, error) {
	if input.ExpectedRevision < 0 {
		return CrossSpaceSyncDirection{}, invalid("invalid_revision", "请提供有效的同步授权修订号")
	}
	return s.changeCrossSpaceSync(ctx, actor, spaceID, relationID, direction, true,
		func(ctx context.Context, tx *sql.Tx, relation CrossSpaceRelation, source, target CrossSpaceRelationEndpoint, state *CrossSpaceSyncDirection) (bool, error) {
			if state.Grant.Revision != input.ExpectedRevision {
				return false, conflict("stale_cross_space_sync_grant_revision", "同步授权已更新，请刷新后重试")
			}
			next := state.Grant
			next.Enabled = input.Enabled
			if input.Enabled {
				if relation.State != crossSpaceRelationActive {
					return false, crossSpaceSyncRelationInactive()
				}
				catalog, err := loadCrossSpaceSyncCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				next.WorkflowIDs, next.Fields, err = resolveCrossSpaceSyncGrant(input, catalog)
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

func (s *Store) SetCrossSpaceSyncRule(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceSyncRuleInput) (CrossSpaceSyncDirection, error) {
	if input.ExpectedRevision < 0 || input.ExpectedGrantRevision < 0 {
		return CrossSpaceSyncDirection{}, invalid("invalid_revision", "请提供有效的同步规则和授权修订号")
	}
	mappings, err := normalizeCrossSpaceSyncMappings(input.Mappings)
	if err != nil {
		return CrossSpaceSyncDirection{}, err
	}
	return s.changeCrossSpaceSync(ctx, actor, spaceID, relationID, direction, false,
		func(ctx context.Context, tx *sql.Tx, relation CrossSpaceRelation, source, target CrossSpaceRelationEndpoint, state *CrossSpaceSyncDirection) (bool, error) {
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
				sourceCatalog, err := loadCrossSpaceSyncCatalog(ctx, tx, actor.TenantID, source)
				if err != nil {
					return false, err
				}
				if !crossSpaceSyncGrantCurrent(state.Grant, sourceCatalog) {
					return false, conflict("cross_space_sync_grant_unavailable", "对端尚未提供有效的同步授权")
				}
				targetCatalog, err := loadCrossSpaceSyncCatalog(ctx, tx, actor.TenantID, target)
				if err != nil {
					return false, err
				}
				if (input.Enabled && len(mappings) == 0) || !crossSpaceSyncMappingsValid(mappings, state.Grant.Fields, targetCatalog.fields) {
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

type crossSpaceSyncChange func(context.Context, *sql.Tx, CrossSpaceRelation, CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint, *CrossSpaceSyncDirection) (bool, error)

func (s *Store) changeCrossSpaceSync(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	grant bool, change crossSpaceSyncChange) (CrossSpaceSyncDirection, error) {
	if direction != CrossSpaceSyncSourceToTarget && direction != CrossSpaceSyncTargetToSource {
		return CrossSpaceSyncDirection{}, invalid("invalid_cross_space_sync_direction", "请选择跨空间同步方向")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CrossSpaceSyncDirection{}, err
	}
	defer tx.Rollback()
	relation, err := crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, true)
	if err != nil {
		return CrossSpaceSyncDirection{}, err
	}
	source, target := crossSpaceSyncEndpoints(relation, direction)
	if grant && source.SpaceID != spaceID || !grant && target.SpaceID != spaceID {
		return CrossSpaceSyncDirection{}, &Error{Code: "cross_space_sync_side_forbidden", Message: "当前空间无权修改此同步方向的配置", Status: 403}
	}
	states, err := loadCrossSpaceSyncDirections(ctx, tx, actor.TenantID, relationID)
	if err != nil {
		return CrossSpaceSyncDirection{}, err
	}
	state := states[direction]
	state.Direction = direction
	changed, err := change(ctx, tx, relation, source, target, &state)
	if err != nil {
		return CrossSpaceSyncDirection{}, err
	}
	if changed {
		if err := persistCrossSpaceSyncDirection(ctx, tx, actor.TenantID, relationID, state); err != nil {
			return CrossSpaceSyncDirection{}, err
		}
		if err := auditCrossSpaceSyncChange(ctx, tx, actor, spaceID, relation, state, grant); err != nil {
			return CrossSpaceSyncDirection{}, err
		}
	}
	result, err := projectCrossSpaceSyncDirection(ctx, tx, actor.TenantID, spaceID, relation, direction, state)
	if err != nil {
		return CrossSpaceSyncDirection{}, err
	}
	return result, tx.Commit()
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

func crossSpaceSyncRelationInactive() error {
	return conflict("cross_space_sync_relation_inactive", "跨空间关系尚未生效或已撤销")
}

func crossSpaceSyncEndpoints(relation CrossSpaceRelation, direction string) (CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint) {
	if direction == CrossSpaceSyncTargetToSource {
		return relation.Target, relation.Source
	}
	return relation.Source, relation.Target
}

func projectCrossSpaceSyncDirection(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	relation CrossSpaceRelation, direction string, state CrossSpaceSyncDirection) (CrossSpaceSyncDirection, error) {
	source, target := crossSpaceSyncEndpoints(relation, direction)
	state.Direction, state.SourceSpaceID, state.TargetSpaceID = direction, source.SpaceID, target.SpaceID
	var sourceCatalog, targetCatalog crossSpaceSyncCatalog
	if relation.State == crossSpaceRelationActive {
		if state.Grant.Enabled || spaceID == source.SpaceID {
			var err error
			sourceCatalog, err = loadCrossSpaceSyncCatalog(ctx, tx, tenantID, source)
			if err != nil {
				return CrossSpaceSyncDirection{}, err
			}
		}
		if state.Rule.Enabled || spaceID == target.SpaceID {
			var err error
			targetCatalog, err = loadCrossSpaceSyncCatalog(ctx, tx, tenantID, target)
			if err != nil {
				return CrossSpaceSyncDirection{}, err
			}
		}
	}
	state.Grant.Current = crossSpaceSyncGrantCurrent(state.Grant, sourceCatalog)
	state.Effective = state.Grant.Current && state.Rule.Enabled && state.Rule.GrantRevision == state.Grant.Revision &&
		crossSpaceSyncMappingsValid(state.Rule.Mappings, state.Grant.Fields, targetCatalog.fields)
	if spaceID == source.SpaceID {
		state.SourceFields, state.SourceWorkflows = sourceCatalog.fields, sourceCatalog.workflows
		state.Rule.Mappings = nil
	} else {
		state.TargetFields = targetCatalog.fields
		if !state.Grant.Current {
			state.Grant.Fields, state.Grant.WorkflowIDs = nil, nil
			state.Rule.Mappings = nil
		} else {
			state.Rule.Mappings = projectCrossSpaceSyncMappings(state.Rule.Mappings, state.Grant.Fields)
		}
	}
	return state, nil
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

func persistCrossSpaceSyncDirection(ctx context.Context, tx *sql.Tx, tenantID, relationID string, state CrossSpaceSyncDirection) error {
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

func auditCrossSpaceSyncChange(ctx context.Context, tx *sql.Tx, actor Principal, initiator string, relation CrossSpaceRelation,
	state CrossSpaceSyncDirection, grant bool) error {
	eventType, resourceType := "space.cross_space_sync_rule_updated", "cross_space_sync_rule"
	revision, enabled := state.Rule.Revision, state.Rule.Enabled
	if grant {
		eventType, resourceType = "space.cross_space_sync_grant_updated", "cross_space_sync_grant"
		revision, enabled = state.Grant.Revision, state.Grant.Enabled
	}
	resource := eventResource{Type: resourceType, ID: relation.ID, Revision: revision}
	occurredAt := time.Now().UTC()
	for _, spaceID := range []string{relation.Source.SpaceID, relation.Target.SpaceID} {
		details := map[string]any{
			"relationId": relation.ID, "direction": state.Direction, "revision": revision,
			"enabled": enabled, "initiatedHere": spaceID == initiator,
		}
		if err := appendSpaceConfigEvent(ctx, tx, actor, spaceID, eventType, resource, nil, occurredAt, details, details); err != nil {
			return err
		}
	}
	return nil
}
