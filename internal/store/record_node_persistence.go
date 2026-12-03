package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const pinnedRecordNodeFlow = `FROM records r JOIN project_record_flows f
	ON (f.tenant_id, f.project_id, f.config_revision, f.type_id, f.flow_key)
	 = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND f.snapshot ? 'nodeFlow'`

func recordNodeFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (*recordFlowSnapshot, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT f.snapshot `+pinnedRecordNodeFlow, tenantID, projectID, recordID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var flow recordFlowSnapshot
	if err := json.Unmarshal(raw, &flow); err != nil {
		return nil, err
	}
	return &flow, nil
}

func loadRecordNodeState(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, nodes []ProjectWorkflowNode) (recordNodeState, error) {
	nodeIDs := make([]string, 0, len(nodes))
	for _, node := range nodes {
		nodeIDs = append(nodeIDs, node.ID)
	}
	// Keep the newest attempt of each node to preserve its state and numbering,
	// plus one extra recent attempt to signal a longer history.
	return queryRecordNodeAttempts(ctx, tx, `SELECT DISTINCT ON (position) snapshot FROM (
		SELECT latest.position, latest.snapshot
		FROM unnest($4::text[]) AS node(id)
		CROSS JOIN LATERAL (
			SELECT position, snapshot FROM record_node_attempts
			WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3 AND node_id = node.id
			ORDER BY attempt DESC LIMIT 1
		) latest
		UNION ALL
		(SELECT position, snapshot FROM record_node_attempts
		 WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3
		 ORDER BY position DESC LIMIT $5)
	) attempts ORDER BY position`, tenantID, projectID, recordID, nodeIDs, recordNodeAttemptPage+1)
}

func loadActiveRecordNodeAttempts(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (recordNodeState, error) {
	return queryRecordNodeAttempts(ctx, tx, `SELECT snapshot FROM record_node_attempts
		WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3
		AND current_node_id IS NOT NULL AND snapshot->>'state' = 'active'
		ORDER BY position`, tenantID, projectID, recordID)
}

func queryRecordNodeAttempts(ctx context.Context, tx *sql.Tx, query string, args ...any) (recordNodeState, error) {
	attempts, err := queryRows(ctx, tx, func(row scanner) (RecordNodeAttempt, error) {
		var raw []byte
		if err := row.Scan(&raw); err != nil {
			return RecordNodeAttempt{}, err
		}
		var attempt RecordNodeAttempt
		err := json.Unmarshal(raw, &attempt)
		return attempt, err
	}, query, args...)
	return recordNodeState{Attempts: attempts}, err
}

// The locked project serializes node commands. Only changed attempts are rewritten;
// inserting a later attempt never removes or reorders the earlier ones.
func saveRecordNodeState(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, state recordNodeState) error {
	if len(state.Attempts) == 0 {
		return nil
	}
	raw, err := json.Marshal(state.Attempts)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH supplied AS MATERIALIZED (
		SELECT entry->>'nodeId' AS node_id, (entry->>'attempt')::integer AS attempt, entry, position
		FROM jsonb_array_elements($4::jsonb) WITH ORDINALITY AS items(entry, position)
	), changed AS (
		UPDATE record_node_attempts prior SET snapshot = supplied.entry FROM supplied
		WHERE prior.tenant_id = $1 AND prior.project_id = $2 AND prior.record_id = $3
		AND (prior.node_id, prior.attempt) = (supplied.node_id, supplied.attempt)
		AND prior.snapshot IS DISTINCT FROM supplied.entry
	)
	INSERT INTO record_node_attempts (tenant_id, project_id, record_id, node_id, attempt, snapshot)
	SELECT $1, $2, $3, supplied.node_id, supplied.attempt, supplied.entry FROM supplied
	WHERE NOT EXISTS (SELECT 1 FROM record_node_attempts prior
		WHERE prior.tenant_id = $1 AND prior.project_id = $2 AND prior.record_id = $3
		AND (prior.node_id, prior.attempt) = (supplied.node_id, supplied.attempt))
	ORDER BY supplied.position`, tenantID, projectID, recordID, string(raw))
	return err
}

func appendRecordNodeActivated(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, attempt RecordNodeAttempt) error {
	if deliverableNodeActivationInheritsCause(ctx, tx, actor, projectID, record, attempt) {
		cause := mergeAutomationCause(automationCauseFrom(ctx, tx, actor.TenantID), attempt.automationCause)
		ctx = withAutomationCause(ctx, tx, actor.TenantID, cause)
	}
	data := map[string]any{"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": record.WorkflowID}
	return appendEvent(ctx, tx, actor, projectID, "work_item.node_activated", recordResource(record), data)
}

type recordNodeAttemptRef struct {
	NodeID  string `json:"nodeId"`
	Attempt int    `json:"attempt"`
}

func appendRecordNodeConfirmationsRevoked(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, attempts []recordNodeAttemptRef) error {
	if len(attempts) == 0 {
		return nil
	}
	return appendEvent(ctx, tx, actor, projectID, "work_item.node_confirmations_revoked", recordResource(record),
		map[string][]recordNodeAttemptRef{"attempts": attempts})
}

func invalidateRecordNodeRoleVotes(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, before, after map[string][]string) ([]recordNodeAttemptRef, error) {
	state, err := loadActiveRecordNodeAttempts(ctx, tx, tenantID, projectID, recordID)
	if err != nil || len(state.Attempts) == 0 {
		return nil, err
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return nil, errors.New("node attempt has no pinned node workflow")
	}
	nodes := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	var refs []recordNodeAttemptRef
	for i := range state.Attempts {
		attempt := &state.Attempts[i]
		roles := nodes[attempt.NodeID].RoleIDs
		changed := false
		for _, vote := range attempt.Votes {
			if vote.RevokedAt == nil && containsNodeRole(roles, before, vote.MemberID) && !containsNodeRole(roles, after, vote.MemberID) {
				changed = invalidateRecordNodeAttemptVotes(attempt, vote.MemberID) || changed
			}
		}
		if changed {
			refs = append(refs, recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt})
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	return refs, saveRecordNodeState(ctx, tx, tenantID, projectID, recordID, state)
}

func containsNodeRole(roles []string, assignments map[string][]string, memberID string) bool {
	return slices.ContainsFunc(roles, func(role string) bool { return slices.Contains(assignments[role], memberID) })
}

func invalidateRecordNodeMemberVotes(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, memberID string) ([]recordNodeAttemptRef, error) {
	state, err := loadActiveRecordNodeAttempts(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	var refs []recordNodeAttemptRef
	for i := range state.Attempts {
		attempt := &state.Attempts[i]
		if invalidateRecordNodeAttemptVotes(attempt, memberID) {
			refs = append(refs, recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt})
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	return refs, saveRecordNodeState(ctx, tx, tenantID, projectID, recordID, state)
}

func invalidateMemberNodeVotes(ctx context.Context, tx *sql.Tx, actor Principal, projectID, memberID string) error {
	tenantID := actor.TenantID
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT a.record_id FROM (
		SELECT record_id FROM record_role_assignments WHERE (tenant_id,project_id,member_id)=($1,$2,$3)
		UNION
		SELECT record_id FROM record_node_assignees WHERE (tenant_id,project_id,member_id)=($1,$2,$3)
	) a WHERE EXISTS (SELECT 1 FROM record_node_attempts n
			WHERE (n.tenant_id, n.project_id, n.record_id) = ($1, $2, a.record_id)
			AND n.current_node_id IS NOT NULL AND n.snapshot->>'state' = 'active')
		ORDER BY a.record_id`, tenantID, projectID, memberID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		attempts, err := invalidateRecordNodeMemberVotes(ctx, tx, tenantID, projectID, id, memberID)
		if err != nil {
			return err
		}
		if len(attempts) > 0 {
			record := Record{ID: id}
			if err := tx.QueryRowContext(ctx, `UPDATE records SET revision = revision + 1
				WHERE tenant_id = $1 AND project_id = $2 AND id = $3 RETURNING revision`, tenantID, projectID, id).Scan(&record.Revision); err != nil {
				return err
			}
			if err := appendRecordNodeConfirmationsRevoked(ctx, tx, actor, projectID, record, attempts); err != nil {
				return err
			}
		}
	}
	return nil
}
