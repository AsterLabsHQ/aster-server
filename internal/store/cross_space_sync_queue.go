package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	crossSpaceSyncPending   = "pending"
	crossSpaceSyncSucceeded = "succeeded"
	crossSpaceSyncSkipped   = "skipped"
	crossSpaceSyncFailed    = "failed"
	crossSpaceSyncAttempts  = 5
)

type crossSpaceSyncJob struct {
	ID                       string
	TenantID                 string
	SourceEventID            string
	TargetEventID            string
	WorkflowRuleID           string
	RelationID               string
	Direction                string
	GrantRevision            int64
	RuleRevision             int64
	SourceDefinitionRevision int64
	TargetDefinitionRevision int64
	EdgeID                   string
	SourceProjectID          string
	SourceProjectRevision    int64
	SourceRecordID           string
	SourceRevision           int64
	TargetProjectID          string
	TargetProjectRevision    int64
	TargetRecordID           string
	TargetRevision           int64
	TargetNodeID             string
	TargetNodeAttempt        int
	FieldIDs                 []string
	NodeSync                 *crossSpaceNodeSyncJobData
}

type crossSpaceSyncEnqueueCandidate struct {
	RelationID               string                     `json:"relation_id"`
	Direction                string                     `json:"direction"`
	GrantRevision            int64                      `json:"grant_revision"`
	RuleRevision             int64                      `json:"rule_revision"`
	SourceDefinitionRevision int64                      `json:"source_definition_revision"`
	TargetDefinitionRevision int64                      `json:"target_definition_revision"`
	EdgeID                   string                     `json:"edge_id"`
	SourceProjectRevision    int64                      `json:"source_project_revision"`
	TargetProjectID          string                     `json:"target_project_id"`
	TargetProjectRevision    int64                      `json:"target_project_revision"`
	TargetRecordID           string                     `json:"target_record_id"`
	TargetRevision           int64                      `json:"target_revision"`
	FieldIDs                 json.RawMessage            `json:"field_ids"`
	WorkflowRuleID           string                     `json:"workflow_rule_id"`
	TargetNodeID             string                     `json:"target_node_id"`
	TargetNodeAttempt        int                        `json:"target_node_attempt"`
	NodeSync                 *crossSpaceNodeSyncJobData `json:"node_sync,omitempty"`
}

const crossSpaceSyncEdgesSQL = `WITH edges AS (
	SELECT id, relation_id, target_project_id, target_record_id, 'source_to_target' AS direction
	FROM cross_space_record_links WHERE (tenant_id, source_project_id, source_record_id) = ($1, $2, $3)
	UNION ALL
	SELECT id, relation_id, source_project_id, source_record_id, 'target_to_source'
	FROM cross_space_record_links WHERE (tenant_id, target_project_id, target_record_id) = ($1, $2, $3)
)`

const crossSpaceSyncCandidateColumnsSQL = `edge.relation_id, edge.direction, rule.grant_revision, rule.rule_revision,
	CASE WHEN edge.direction = 'source_to_target' THEN epoch.left_revision ELSE epoch.right_revision END,
	CASE WHEN edge.direction = 'source_to_target' THEN epoch.right_revision ELSE epoch.left_revision END,
	edge.id, origin_project.current_config_revision, edge.target_project_id, receiver_project.current_config_revision,
	edge.target_record_id, receiver.revision`

const crossSpaceSyncCandidateFromSQL = `FROM edges edge
	JOIN cross_space_relations relation ON (relation.tenant_id, relation.id) = ($1, edge.relation_id)
	JOIN records origin ON (origin.tenant_id, origin.project_id, origin.id) = ($1, $2, $3)
	JOIN records receiver ON (receiver.tenant_id, receiver.project_id, receiver.id) = ($1, edge.target_project_id, edge.target_record_id)
	JOIN active_projects origin_project ON (origin_project.tenant_id, origin_project.id) = ($1, $2)
	JOIN active_projects receiver_project ON (receiver_project.tenant_id, receiver_project.id) = ($1, edge.target_project_id) ` + crossSpaceSyncEpochSQL

const crossSpaceSyncEpochSQL = `CROSS JOIN LATERAL (
		SELECT CASE WHEN relation.source_project_id IS NOT NULL THEN CASE
			WHEN relation.source_project_id = CASE WHEN edge.direction = 'source_to_target' THEN origin.project_id ELSE receiver.project_id END
			THEN cross_space_project_definition_revision($1, relation.source_space_id, relation.source_project_id) END
		WHEN relation.source_template_id IS NULL THEN (
			SELECT max(revision) FROM space_config_releases WHERE (tenant_id, space_id) = ($1, relation.source_space_id)
		) ELSE (
			SELECT current_revision FROM project_templates WHERE (tenant_id, space_id, id) = ($1, relation.source_space_id, relation.source_template_id)
		) END AS left_revision,
		CASE WHEN relation.target_project_id IS NOT NULL THEN CASE
			WHEN relation.target_project_id = CASE WHEN edge.direction = 'source_to_target' THEN receiver.project_id ELSE origin.project_id END
			THEN cross_space_project_definition_revision($1, relation.target_space_id, relation.target_project_id) END
		WHEN relation.target_template_id IS NULL THEN (
			SELECT max(revision) FROM space_config_releases WHERE (tenant_id, space_id) = ($1, relation.target_space_id)
		) ELSE (
			SELECT current_revision FROM project_templates WHERE (tenant_id, space_id, id) = ($1, relation.target_space_id, relation.target_template_id)
		) END AS right_revision
	) epoch`

const crossSpaceSyncCandidateWhereSQL = `WHERE relation.state = 'active' AND rule.grant_enabled AND rule.rule_enabled
	AND rule.rule_grant_revision = rule.grant_revision
	AND origin.revision = $4 AND origin.archived_at IS NULL AND receiver.archived_at IS NULL
	AND origin.deleted_at IS NULL AND receiver.deleted_at IS NULL
	AND origin.flow_key = ANY(rule.grant_workflow_ids)
	AND epoch.left_revision > 0 AND epoch.right_revision > 0
	AND origin_project.current_config_revision > 0 AND receiver_project.current_config_revision > 0`

func scanCrossSpaceSyncEnqueueCandidate(row scanner) (crossSpaceSyncEnqueueCandidate, error) {
	var item crossSpaceSyncEnqueueCandidate
	err := row.Scan(&item.RelationID, &item.Direction, &item.GrantRevision, &item.RuleRevision, &item.SourceDefinitionRevision,
		&item.TargetDefinitionRevision, &item.EdgeID, &item.SourceProjectRevision, &item.TargetProjectID,
		&item.TargetProjectRevision, &item.TargetRecordID, &item.TargetRevision, &item.FieldIDs, &item.WorkflowRuleID,
		&item.TargetNodeID, &item.TargetNodeAttempt)
	return item, err
}

// enqueueCrossSpaceSync runs under the source project write lock, after the
// source audit row has been appended. fieldIDs already reflects event-time ACL.
func enqueueCrossSpaceSync(ctx context.Context, tx *sql.Tx, principal Principal, projectID, recordID, eventID string, revision int64, fieldIDs []string) error {
	if len(fieldIDs) == 0 || principal.crossSpaceSync != nil || principal.automation != nil {
		return nil
	}
	candidates, err := queryRows(ctx, tx, scanCrossSpaceSyncEnqueueCandidate, crossSpaceSyncEdgesSQL+`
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
		AND cardinality(mapped.field_ids) > 0`, principal.TenantID, projectID, recordID, revision, fieldIDs)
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
			allowed, err = crossSpaceSyncEnqueueAuthorized(ctx, tx, principal.TenantID, candidate)
			if err != nil {
				return err
			}
			eligible[key] = allowed
		}
		if allowed {
			ready = append(ready, candidate)
		}
	}
	return insertCrossSpaceSyncCandidates(ctx, tx, principal.TenantID, eventID, projectID, recordID, revision, ready)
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
		source_project_revision, source_record_id, source_revision, target_project_id, target_project_revision, target_record_id, target_revision,
		field_ids, workflow_rule_id, target_node_id, target_node_attempt, node_sync)
	SELECT $1, $2, item.relation_id, item.direction, item.grant_revision, item.rule_revision, item.source_definition_revision,
		item.target_definition_revision, item.edge_id, $3, item.source_project_revision, $4, $5, item.target_project_id,
		item.target_project_revision, item.target_record_id, item.target_revision, item.field_ids, item.workflow_rule_id, item.target_node_id, item.target_node_attempt, item.node_sync
	FROM jsonb_to_recordset($6::jsonb) AS item(relation_id text, direction text, grant_revision bigint, rule_revision bigint,
		source_definition_revision bigint, target_definition_revision bigint, edge_id text, source_project_revision bigint,
		target_project_id text, target_project_revision bigint, target_record_id uuid, target_revision bigint,
		field_ids text[], workflow_rule_id text, target_node_id text, target_node_attempt integer, node_sync jsonb)
	ON CONFLICT ON CONSTRAINT cross_space_sync_jobs_event_edge_rule_key DO NOTHING`, tenantID, eventID, projectID, recordID, revision, string(payload))
	return err
}

func crossSpaceSyncEnqueueAuthorized(ctx context.Context, tx *sql.Tx, tenantID string, candidate crossSpaceSyncEnqueueCandidate) (bool, error) {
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
	sourceCatalog, err := loadCrossSpaceSyncCatalog(ctx, tx, tenantID, source)
	if err != nil || sourceCatalog.revision != candidate.SourceDefinitionRevision || !crossSpaceSyncGrantCurrent(grant, sourceCatalog) {
		return false, err
	}
	targetCatalog, err := loadCrossSpaceSyncCatalog(ctx, tx, tenantID, target)
	if err != nil {
		return false, err
	}
	return targetCatalog.revision == candidate.TargetDefinitionRevision && len(targetCatalog.workflows) > 0 &&
		crossSpaceSyncMappingsValid(rule.Mappings, grant.Fields, targetCatalog.fields), nil
}

// RunNextCrossSpaceSync processes one ready job. Job selection takes no locks;
// the consume transaction always takes projects, spaces, job, then relation.
func (s *Store) RunNextCrossSpaceSync(ctx context.Context) (bool, error) {
	candidates, err := queryRows(ctx, s.db, func(row scanner) (crossSpaceSyncJob, error) {
		var job crossSpaceSyncJob
		err := row.Scan(&job.TenantID, &job.ID, &job.SourceProjectID, &job.TargetProjectID)
		return job, err
	}, `SELECT job.tenant_id, job.id, job.source_project_id, job.target_project_id FROM cross_space_sync_jobs job
		LEFT JOIN projects source ON (source.tenant_id, source.id) = (job.tenant_id, job.source_project_id)
		LEFT JOIN projects target ON (target.tenant_id, target.id) = (job.tenant_id, job.target_project_id)
		WHERE job.status = 'pending' AND job.next_attempt_at <= now()
		AND (source.id IS NULL OR project_scope_is_active(source.tenant_id, source.id))
		AND (target.id IS NULL OR project_scope_is_active(target.tenant_id, target.id))
		ORDER BY job.next_attempt_at, job.created_at, job.tenant_id, job.id LIMIT 16`)
	if err != nil {
		return false, err
	}
	for _, candidate := range candidates {
		worked, err := s.consumeCrossSpaceSync(ctx, candidate)
		if worked || err != nil {
			return worked, err
		}
	}
	return false, nil
}

func (s *Store) consumeCrossSpaceSync(ctx context.Context, candidate crossSpaceSyncJob) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, candidate.TenantID, false); err != nil {
		return false, err
	}
	type endpoint struct {
		spaceID string
		active  bool
	}
	endpoints, err := queryRows(ctx, tx, func(row scanner) (endpoint, error) {
		var item endpoint
		err := row.Scan(&item.spaceID, &item.active)
		return item, err
	}, `SELECT space_id, project_scope_is_active(tenant_id, id) FROM projects WHERE tenant_id = $1 AND id IN ($2, $3)
		ORDER BY id COLLATE "C" FOR UPDATE SKIP LOCKED`, candidate.TenantID, candidate.SourceProjectID, candidate.TargetProjectID)
	if err != nil {
		return false, err
	}
	// A recycled project retains its pending jobs for restoration. Recheck after
	// locking both endpoints because the unlocked queue selection can become stale.
	for _, item := range endpoints {
		if !item.active {
			return false, nil
		}
	}
	if len(endpoints) != 2 {
		var count int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1 AND id IN ($2, $3)`,
			candidate.TenantID, candidate.SourceProjectID, candidate.TargetProjectID).Scan(&count)
		if err != nil || count == 2 {
			return false, err
		}
		// A receiver removed after unlink must not leave an unclaimable pending job.
	} else if endpoints[0].spaceID != endpoints[1].spaceID {
		if err := lockSpacePair(ctx, tx, candidate.TenantID, endpoints[0].spaceID, endpoints[1].spaceID, true); err != nil {
			return false, err
		}
	}

	job, attempts, err := loadReadyCrossSpaceSyncJob(ctx, tx, candidate)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(endpoints) != 2 || endpoints[0].spaceID == endpoints[1].spaceID {
		return finishCrossSpaceSync(ctx, tx, job, crossSpaceSyncSkipped, "endpoint_unavailable", 0)
	}
	var relationState string
	err = tx.QueryRowContext(ctx, `SELECT state FROM cross_space_relations WHERE (tenant_id, id) = ($1, $2) FOR SHARE`,
		job.TenantID, job.RelationID).Scan(&relationState)
	if err != nil {
		return false, err
	}
	if relationState != crossSpaceRelationActive {
		return finishCrossSpaceSync(ctx, tx, job, crossSpaceSyncSkipped, "relation_unavailable", 0)
	}
	return runCrossSpaceSyncJob(ctx, tx, job, attempts)
}

func loadReadyCrossSpaceSyncJob(ctx context.Context, tx *sql.Tx, candidate crossSpaceSyncJob) (crossSpaceSyncJob, int, error) {
	job := candidate
	var attempts int
	var rawFieldIDs, rawNodeSync []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(source_event_id,''), COALESCE(target_event_id,''), relation_id, direction, grant_revision, rule_revision,
		source_definition_revision, target_definition_revision, edge_id, source_project_revision,
		source_record_id, source_revision, target_project_revision, target_record_id, target_revision, to_jsonb(field_ids), workflow_rule_id,
		target_node_id, target_node_attempt, node_sync, attempts
		FROM cross_space_sync_jobs WHERE (tenant_id, id, source_project_id, target_project_id) = ($1, $2, $3, $4)
		AND status = 'pending' AND next_attempt_at <= now() FOR UPDATE SKIP LOCKED`,
		job.TenantID, job.ID, job.SourceProjectID, job.TargetProjectID).Scan(&job.SourceEventID, &job.TargetEventID, &job.RelationID, &job.Direction,
		&job.GrantRevision, &job.RuleRevision, &job.SourceDefinitionRevision, &job.TargetDefinitionRevision, &job.EdgeID,
		&job.SourceProjectRevision, &job.SourceRecordID, &job.SourceRevision, &job.TargetProjectRevision, &job.TargetRecordID,
		&job.TargetRevision, &rawFieldIDs, &job.WorkflowRuleID, &job.TargetNodeID, &job.TargetNodeAttempt, &rawNodeSync, &attempts)
	if err != nil {
		return job, 0, err
	}
	if len(rawNodeSync) != 0 {
		if err := json.Unmarshal(rawNodeSync, &job.NodeSync); err != nil {
			return job, 0, err
		}
	}
	return job, attempts, json.Unmarshal(rawFieldIDs, &job.FieldIDs)
}

// A later update to a field supersedes this job even if the later edit was
// private, disabled, or produced by reverse sync and therefore queued no job.
// Compare the retained value with the original audit change as a second guard.
func currentCrossSpaceSyncSourceFields(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) ([]string, error) {
	return queryRows(ctx, tx, func(row scanner) (string, error) {
		var fieldID string
		err := row.Scan(&fieldID)
		return fieldID, err
	}, `SELECT requested.id FROM unnest($6::text[]) requested(id)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)
		JOIN audit_events origin ON (origin.tenant_id, origin.project_id, origin.id) = ($1, $2, $4)
		WHERE r.revision >= $5 AND r.archived_at IS NULL AND r.deleted_at IS NULL
		AND origin.resource_type = 'work_item' AND origin.resource_id = r.id::text
		AND origin.event_type = 'work_item.updated' AND origin.resource_revision = $5
		AND EXISTS (SELECT 1 FROM jsonb_array_elements(origin.private_changes) change
			WHERE change->>'field' = 'value' AND change->>'fieldId' = requested.id
			AND change->'before' IS DISTINCT FROM change->'after'
			AND change->'after' = COALESCE(r.attributes->requested.id, 'null'::jsonb))
		AND NOT EXISTS (SELECT 1 FROM audit_events newer
			WHERE (newer.tenant_id, newer.project_id, newer.resource_id) = (r.tenant_id, r.project_id, r.id::text)
			AND newer.resource_type = 'work_item' AND newer.event_type = 'work_item.updated'
			AND newer.private_changes IS NOT NULL AND newer.resource_revision > $5
			AND newer.private_changes @> jsonb_build_array(jsonb_build_object('field', 'value', 'fieldId', requested.id)))
		ORDER BY requested.id COLLATE "C"`, job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceEventID,
		job.SourceRevision, job.FieldIDs)
}

func runCrossSpaceSyncJob(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, attempts int) (bool, error) {
	var crossedRecovery bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r WHERE r.tenant_id=$1
		AND (((r.project_id,r.id)=($2,$3) AND r.recovered_revision>$4)
		OR ((r.project_id,r.id)=($5,$6) AND r.recovered_revision>$7)))`,
		job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceRevision, job.TargetProjectID, job.TargetRecordID, job.TargetRevision).
		Scan(&crossedRecovery)
	if err != nil {
		return false, err
	}
	if crossedRecovery {
		return finishCrossSpaceSync(ctx, tx, job, crossSpaceSyncSkipped, "work_item_recovered_since_event", 0)
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT cross_space_sync_apply`); err != nil {
		return false, err
	}
	apply := applyCrossSpaceSyncJob
	if job.NodeSync != nil {
		apply = applyCrossSpaceNodeSyncJob
	} else if job.WorkflowRuleID != "" {
		apply = applyCrossSpaceFlowJob
	}
	status, code, applyErr := apply(ctx, tx, job)
	if applyErr == nil && status != crossSpaceSyncSucceeded && status != crossSpaceSyncSkipped && status != crossSpaceSyncFailed {
		applyErr = errors.New("invalid cross-space sync job outcome")
	}
	if applyErr != nil || status != crossSpaceSyncSucceeded {
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT cross_space_sync_apply`); err != nil {
			return false, errors.Join(applyErr, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT cross_space_sync_apply`); err != nil {
		return false, errors.Join(applyErr, err)
	}
	delaySeconds := 0
	if applyErr != nil {
		status, code = crossSpaceSyncFailed, "attempts_exhausted"
		if attempts+1 < crossSpaceSyncAttempts {
			status, code, delaySeconds = crossSpaceSyncPending, "retryable_error", 1<<attempts
		}
	}
	worked, err := finishCrossSpaceSync(ctx, tx, job, status, code, delaySeconds)
	if applyErr != nil {
		return worked, errors.Join(fmt.Errorf("apply cross-space sync job: %w", applyErr), err)
	}
	return worked, err
}

func finishCrossSpaceSync(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, status, code string, delaySeconds int) (bool, error) {
	_, err := tx.ExecContext(ctx, `UPDATE cross_space_sync_jobs
		SET status = $3, code = $4, attempts = attempts + 1, updated_at = clock_timestamp(),
			next_attempt_at = CASE WHEN $3 = 'pending' THEN clock_timestamp() + $5::integer * interval '1 second' ELSE next_attempt_at END,
			finished_at = CASE WHEN $3 = 'pending' THEN NULL ELSE clock_timestamp() END
		WHERE (tenant_id, id) = ($1, $2)`, job.TenantID, job.ID, status, code, delaySeconds)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
