package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const crossSpaceSyncEdgesSQL = `WITH edges AS (
	SELECT id, relation_id, target_project_id, target_record_id, 'source_to_target' AS direction
	FROM cross_space_record_links WHERE (tenant_id, source_project_id, source_record_id) = ($1, $2, $3)
	UNION ALL
	SELECT id, relation_id, source_project_id, source_record_id, 'target_to_source'
	FROM cross_space_record_links WHERE (tenant_id, target_project_id, target_record_id) = ($1, $2, $3)
)`

const crossSpaceSyncCandidateColumnsSQL = `edge.relation_id, edge.direction, rule.grant_revision, rule.rule_revision,
	epoch.source_revision, epoch.target_revision, edge.id, edge.target_project_id, edge.target_record_id, receiver.revision`

const crossSpaceSyncCandidateFromSQL = `FROM edges edge
	JOIN cross_space_relations relation ON (relation.tenant_id, relation.id) = ($1, edge.relation_id)
	JOIN records origin ON (origin.tenant_id, origin.project_id, origin.id) = ($1, $2, $3)
	JOIN records receiver ON (receiver.tenant_id, receiver.project_id, receiver.id) = ($1, edge.target_project_id, edge.target_record_id)
	JOIN active_projects origin_project ON (origin_project.tenant_id, origin_project.id) = ($1, $2)
	JOIN active_projects receiver_project ON (receiver_project.tenant_id, receiver_project.id) = ($1, edge.target_project_id) ` + crossSpaceSyncEpochSQL

// Job eligibility is pinned to the published definitions, independent of project content edits.
const crossSpaceSyncEpochSQL = `CROSS JOIN LATERAL (
        SELECT COALESCE((SELECT revision FROM project_config_revisions
            WHERE (tenant_id, project_id) = (origin_project.tenant_id, origin_project.id)
            AND revision <= origin_project.current_config_revision AND (revision = 1 OR definition_draft_revision IS NOT NULL)
            ORDER BY revision DESC LIMIT 1), 0) AS source_revision,
            COALESCE((SELECT revision FROM project_config_revisions
            WHERE (tenant_id, project_id) = (receiver_project.tenant_id, receiver_project.id)
            AND revision <= receiver_project.current_config_revision AND (revision = 1 OR definition_draft_revision IS NOT NULL)
            ORDER BY revision DESC LIMIT 1), 0) AS target_revision
    ) epoch`

const crossSpaceSyncCandidateWhereSQL = `WHERE relation.state = 'active' AND rule.grant_enabled AND rule.rule_enabled
	AND rule.rule_grant_revision = rule.grant_revision
	AND origin.revision = $4 AND origin.archived_at IS NULL AND receiver.archived_at IS NULL
	AND origin.deleted_at IS NULL AND receiver.deleted_at IS NULL
	AND origin.flow_key = ANY(rule.grant_workflow_ids)
	AND epoch.source_revision > 0 AND epoch.target_revision > 0`

func scanCrossSpaceSyncEnqueueCandidate(row scanner) (crossSpaceSyncEnqueueCandidate, error) {
	var item crossSpaceSyncEnqueueCandidate
	err := row.Scan(&item.RelationID, &item.Direction, &item.GrantRevision, &item.RuleRevision, &item.SourceDefinitionRevision,
		&item.TargetDefinitionRevision, &item.EdgeID, &item.TargetProjectID,
		&item.TargetRecordID, &item.TargetRevision, &item.FieldIDs, &item.WorkflowRuleID,
		&item.TargetNodeID, &item.TargetNodeAttempt)
	return item, err
}

// enqueueCrossSpaceSync runs under the source project write lock, after the
// source audit row has been appended. fieldIDs already reflects event-time ACL.
func (s *Service) enqueueCrossSpaceSync(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, eventID string, revision int64, fieldIDs []string) error {
	if len(fieldIDs) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, crossSpaceSyncEdgesSQL+`
	SELECT `+crossSpaceSyncCandidateColumnsSQL+`, to_jsonb(mapped.field_ids), '', '', 0 `+crossSpaceSyncCandidateFromSQL+`
	JOIN cross_space_sync_directions rule ON (rule.tenant_id, rule.relation_id, rule.direction) = ($1, edge.relation_id, edge.direction)
	CROSS JOIN LATERAL (
		SELECT ARRAY(
			SELECT DISTINCT changed.id COLLATE "C"
			FROM unnest($5::text[]) changed(id)
			WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(rule.rule_mappings) mapping WHERE mapping->>'sourceFieldId' = changed.id)
			AND EXISTS (SELECT 1 FROM jsonb_array_elements(rule.grant_fields) field WHERE field->>'id' = changed.id)
			ORDER BY changed.id COLLATE "C"
		) AS field_ids
	) mapped `+crossSpaceSyncCandidateWhereSQL+`
		AND cardinality(mapped.field_ids) > 0`, tenantID, projectID, recordID, revision, fieldIDs)
	if err != nil {
		return err
	}
	candidates, err := platformdb.ScanRows(rows, scanCrossSpaceSyncEnqueueCandidate)
	if err != nil {
		return err
	}

	type ruleKey struct{ relationID, direction string }
	eligible := make(map[ruleKey]bool)
	ready := candidates[:0]
	for _, candidate := range candidates {
		key := ruleKey{candidate.RelationID, candidate.Direction}
		allowed, exists := eligible[key]
		if !exists {
			allowed, err = s.crossSpaceSyncEnqueueAuthorized(ctx, tx, tenantID, candidate)
			if err != nil {
				return err
			}
			eligible[key] = allowed
		}
		if allowed {
			ready = append(ready, candidate)
		}
	}
	return insertCrossSpaceSyncCandidates(ctx, tx, tenantID, eventID, projectID, recordID, revision, ready)
}

func insertCrossSpaceSyncCandidates(ctx context.Context, tx *sql.Tx, tenantID, eventID, projectID, recordID string,
	revision int64, candidates []crossSpaceSyncEnqueueCandidate) error {
	if len(candidates) == 0 {
		return nil
	}
	payload, err := json.Marshal(candidates)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_space_sync_jobs (tenant_id, source_event_id, relation_id, direction,
		grant_revision, rule_revision, source_definition_revision, target_definition_revision, edge_id, source_project_id,
		source_record_id, source_revision, target_project_id, target_record_id, target_revision,
		field_ids, workflow_rule_id, target_node_id, target_node_attempt, node_sync)
	SELECT $1, $2, item.relation_id, item.direction, item.grant_revision, item.rule_revision, item.source_definition_revision,
		item.target_definition_revision, item.edge_id, $3, $4, $5, item.target_project_id,
		item.target_record_id, item.target_revision, item.field_ids, item.workflow_rule_id, item.target_node_id, item.target_node_attempt, item.node_sync
	FROM jsonb_to_recordset($6::jsonb) AS item(relation_id text, direction text, grant_revision bigint, rule_revision bigint,
		source_definition_revision bigint, target_definition_revision bigint, edge_id text,
		target_project_id text, target_record_id uuid, target_revision bigint,
		field_ids text[], workflow_rule_id text, target_node_id text, target_node_attempt integer, node_sync jsonb)
	ON CONFLICT ON CONSTRAINT cross_space_sync_jobs_event_edge_rule_key DO NOTHING`, tenantID, eventID, projectID, recordID, revision, string(payload))
	return err
}

func (s *Service) crossSpaceSyncEnqueueAuthorized(ctx context.Context, tx *sql.Tx, tenantID string, candidate crossSpaceSyncEnqueueCandidate) (bool, error) {
	relation, err := loadCrossSpaceRelation(ctx, tx, tenantID, candidate.RelationID, false)
	if err != nil || relation.State != crossSpaceRelationActive {
		return false, err
	}
	states, err := loadCrossSpaceSyncDirections(ctx, tx, tenantID, relation.ID)
	if err != nil {
		return false, err
	}
	state := states[candidate.Direction]
	grant, rule := state.Grant, state.Rule
	if !grant.Enabled || !rule.Enabled || grant.Revision != candidate.GrantRevision ||
		rule.Revision != candidate.RuleRevision || rule.GrantRevision != grant.Revision {
		return false, nil
	}
	source, target := crossSpaceSyncEndpoints(relation, candidate.Direction)
	sourceCatalog, err := s.collaborators.Sync.LoadSyncCatalog(ctx, tx, tenantID, source)
	if err != nil || sourceCatalog.Revision != candidate.SourceDefinitionRevision || !crossspacemodel.CrossSpaceSyncGrantCurrent(grant, sourceCatalog) {
		return false, err
	}
	targetCatalog, err := s.collaborators.Sync.LoadSyncCatalog(ctx, tx, tenantID, target)
	if err != nil {
		return false, err
	}
	return targetCatalog.Revision == candidate.TargetDefinitionRevision && len(targetCatalog.Workflows) > 0 &&
		crossspacemodel.CrossSpaceSyncMappingsValid(rule.Mappings, grant.Fields, targetCatalog.Fields), nil
}
