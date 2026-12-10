package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/workitemkit"
)

var _ configmodel.RecordNumberSeriesWriter = PersistRecordNumberSeriesTx

// PersistRecordNumberSeriesTx writes immutable work-item number series rows
// inside the caller's definition publication transaction.
func PersistRecordNumberSeriesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, series []configmodel.RecordNumberSeries) error {
	if len(series) == 0 {
		return nil
	}
	ids, prefixes := make([]string, 0, len(series)), make([]string, 0, len(series))
	for _, entry := range series {
		ids, prefixes = append(ids, entry.ID), append(prefixes, entry.Prefix)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_record_number_series (tenant_id, project_id, id, prefix, next_number)
		SELECT $1, $2, series.id, series.prefix, 1 FROM unnest($3::text[], $4::text[]) AS series(id, prefix)
		ON CONFLICT DO NOTHING`, tenantID, projectID, ids, prefixes); err != nil {
		return err
	}
	// Verify immutable associations, including series absent from the current configuration.
	var exact bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*) = $5 FROM project_record_number_series stored
		JOIN unnest($3::text[], $4::text[]) AS series(id, prefix) USING (id, prefix)
		WHERE stored.tenant_id = $1 AND stored.project_id = $2`, tenantID, projectID, ids, prefixes, int64(len(series))).Scan(&exact); err != nil {
		return err
	}
	if !exact {
		return conflict("record_number_series_conflict", "编号系列的前缀不能修改，已使用的前缀不能分配给新系列")
	}
	return nil
}

// ClearInactiveMemberAssignmentsTx clears archived/deleted record assignments
// of a removed project member, increments the affected record revisions, and
// appends one assignee change event per record through events inside the
// caller's transaction.
func ClearInactiveMemberAssignmentsTx(ctx context.Context, tx *sql.Tx, events workitemkit.ProjectEventWriter, actor Actor, projectID, memberID string) error {
	if events == nil {
		return errors.New("workitem project event writer is required")
	}
	type assignmentChange struct {
		id       string
		revision int64
		before   []string
	}
	rows, err := tx.QueryContext(ctx, `WITH affected AS (
		SELECT r.id, (
			SELECT jsonb_agg(m.member_id ORDER BY m.member_id) FROM record_assignees m
			WHERE (m.tenant_id, m.project_id, m.record_id) = (r.tenant_id, r.project_id, r.id)
		) AS assignees
		FROM record_assignees a
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = (a.tenant_id, a.project_id, a.record_id)
		WHERE a.tenant_id = $1 AND a.project_id = $2 AND a.member_id = $3 AND (r.archived_at IS NOT NULL OR r.deleted_at IS NOT NULL)
	), deleted AS (
		DELETE FROM record_assignees a USING affected
		WHERE a.tenant_id = $1 AND a.project_id = $2 AND a.member_id = $3 AND a.record_id = affected.id
		RETURNING a.record_id
	), revised AS (
		UPDATE records r SET revision = revision + 1 FROM deleted
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = deleted.record_id RETURNING r.id, r.revision
	)
	SELECT revised.id, revised.revision, affected.assignees
	FROM revised JOIN affected USING (id) ORDER BY revised.id`, actor.TenantID(), projectID, memberID)
	if err != nil {
		return err
	}
	changes, err := func() ([]assignmentChange, error) {
		defer rows.Close()
		changes := make([]assignmentChange, 0)
		for rows.Next() {
			var change assignmentChange
			var members []byte
			if err := rows.Scan(&change.id, &change.revision, &members); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(members, &change.before); err != nil {
				return nil, err
			}
			changes = append(changes, change)
		}
		return changes, rows.Err()
	}()
	if err != nil {
		return err
	}
	for _, change := range changes {
		assignees := slices.DeleteFunc(slices.Clone(change.before), func(id string) bool { return id == memberID })
		resource := ProjectEventResource{Type: "work_item", ID: change.id, Revision: change.revision}
		if err := events.AppendProjectEvent(ctx, tx, actor, projectID, eventkit.RecordAssigneesChangedEvent, resource,
			map[string][]string{"previousAssigneeIds": change.before, "assigneeIds": assignees}); err != nil {
			return err
		}
	}
	return nil
}

// ClearMemberRecordRolesTx removes a project member's record role assignments
// using set-based revision updates, invalidating active node votes only on
// records that actually have active node attempts.
func ClearMemberRecordRolesTx(ctx context.Context, tx *sql.Tx, events workitemkit.ProjectEventWriter, actor Actor, projectID, memberID string) error {
	if events == nil {
		return errors.New("workitem project event writer is required")
	}
	changes, err := recordAssignmentWriter{}.RemoveMemberRecordRolesTx(ctx, tx, actor.TenantID(), projectID, memberID)
	if err != nil || len(changes) == 0 {
		return err
	}
	recordIDs := make([]string, len(changes))
	for i, item := range changes {
		recordIDs[i] = item.RecordID
	}
	// Batch-increment record revisions in one set-based UPDATE.
	revRows, err := tx.QueryContext(ctx, `UPDATE records SET revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND id = ANY($3::uuid[])
		RETURNING id::text, revision`, actor.TenantID(), projectID, recordIDs)
	revisions := make(map[string]int64, len(changes))
	if err == nil {
		_, err = scanRows(revRows, nil, func(row scanner) (struct{}, error) {
			var id string
			var rev int64
			if err := row.Scan(&id, &rev); err != nil {
				return struct{}{}, err
			}
			revisions[id] = rev
			return struct{}{}, nil
		})
	}
	if err != nil {
		return err
	}
	// Pre-filter to records that actually have active node attempts before revoking votes.
	activeRows, err := tx.QueryContext(ctx, `SELECT DISTINCT record_id::text FROM record_node_attempts
		WHERE tenant_id = $1 AND project_id = $2 AND record_id = ANY($3::uuid[])
			AND current_node_id IS NOT NULL AND snapshot->>'state' = 'active'`,
		actor.TenantID(), projectID, recordIDs)
	activeIDs, err := scanRows(activeRows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	hasActiveAttempt := make(map[string]bool, len(activeIDs))
	for _, id := range activeIDs {
		hasActiveAttempt[id] = true
	}
	for _, item := range changes {
		var attempts []recordNodeAttemptRef
		if hasActiveAttempt[item.RecordID] {
			attempts, err = invalidateRecordNodeMemberVotes(ctx, tx, actor.TenantID(), projectID, item.RecordID, memberID)
			if err != nil {
				return err
			}
		}
		if _, err := revokeMemberPendingCosignIntentsTx(ctx, tx, actor.TenantID(), projectID, item.RecordID, "", 0, memberID, "role_removed"); err != nil {
			return err
		}
		resource := ProjectEventResource{Type: "work_item", ID: item.RecordID, Revision: revisions[item.RecordID]}
		if err := events.AppendProjectEvent(ctx, tx, actor, projectID, eventkit.RecordRolesChangedEvent, resource,
			map[string][]string{"roleIds": item.RoleIDs}); err != nil {
			return err
		}
		if len(attempts) > 0 {
			if err := events.AppendProjectEvent(ctx, tx, actor, projectID, "work_item.node_confirmations_revoked", resource,
				map[string][]recordNodeAttemptRef{"attempts": attempts}); err != nil {
				return err
			}
		}
	}
	return nil
}

// ClearMemberNodeAssigneesTx explicitly removes a project member's independent
// node assignee rows before project_members deletion, bumping record revisions
// once per affected record and emitting work_item.node_assignees_changed events.
func ClearMemberNodeAssigneesTx(ctx context.Context, tx *sql.Tx, events workitemkit.ProjectEventWriter, actor Actor, projectID, memberID string) error {
	if events == nil {
		return errors.New("workitem project event writer is required")
	}
	type nodeAssigneeRemoval struct {
		recordID   string
		nodeID     string
		workflowID string
		revision   int64
		before     []string
	}
	rows, err := tx.QueryContext(ctx, `WITH affected AS (
		SELECT na.record_id, na.node_id, r.flow_key AS workflow_id, (
			SELECT jsonb_agg(m.member_id ORDER BY m.member_id) FROM record_node_assignees m
			WHERE (m.tenant_id, m.project_id, m.record_id, m.node_id) = (na.tenant_id, na.project_id, na.record_id, na.node_id)
		) AS members
		FROM record_node_assignees na
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = (na.tenant_id, na.project_id, na.record_id)
		WHERE na.tenant_id = $1 AND na.project_id = $2 AND na.member_id = $3
	), deleted AS (
		DELETE FROM record_node_assignees na USING affected
		WHERE na.tenant_id = $1 AND na.project_id = $2 AND na.member_id = $3
			AND na.record_id = affected.record_id AND na.node_id = affected.node_id
		RETURNING na.record_id
	), distinct_records AS (
		SELECT DISTINCT record_id FROM deleted
	), revised AS (
		UPDATE records r SET revision = revision + 1 FROM distinct_records d
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = d.record_id
		RETURNING r.id, r.revision
	)
	SELECT affected.record_id::text, affected.node_id, affected.workflow_id, revised.revision, affected.members
	FROM affected JOIN revised ON revised.id = affected.record_id
	ORDER BY affected.record_id, affected.node_id`, actor.TenantID(), projectID, memberID)
	if err != nil {
		return err
	}
	removals, err := scanRows(rows, nil, func(row scanner) (nodeAssigneeRemoval, error) {
		var item nodeAssigneeRemoval
		var members []byte
		if err := row.Scan(&item.recordID, &item.nodeID, &item.workflowID, &item.revision, &members); err != nil {
			return nodeAssigneeRemoval{}, err
		}
		if err := json.Unmarshal(members, &item.before); err != nil {
			return nodeAssigneeRemoval{}, err
		}
		return item, nil
	})
	if err != nil || len(removals) == 0 {
		return err
	}
	for _, item := range removals {
		if _, err := revokeMemberPendingCosignIntentsTx(ctx, tx, actor.TenantID(), projectID, item.recordID, item.nodeID, 0, memberID, "node_assignee_removed"); err != nil {
			return err
		}
		remaining := slices.DeleteFunc(slices.Clone(item.before), func(id string) bool { return id == memberID })
		if remaining == nil {
			remaining = []string{}
		}
		resource := ProjectEventResource{Type: "work_item", ID: item.recordID, Revision: item.revision}
		if err := events.AppendProjectEvent(ctx, tx, actor, projectID, eventkit.RecordNodeAssigneesChangedEvent, resource,
			map[string]any{
				"nodeId":            item.nodeID,
				"workflowId":        item.workflowID,
				"previousMemberIds": item.before,
				"memberIds":         remaining,
			}); err != nil {
			return err
		}
	}
	return nil
}

// InvalidateMemberNodeVotesTx invalidates active node votes for a demoted,
// removed, or deactivated project member inside the caller's transaction.
func InvalidateMemberNodeVotesTx(ctx context.Context, tx *sql.Tx, events workitemkit.ProjectEventWriter, actor Actor, projectID, memberID string) error {
	if events == nil {
		return errors.New("workitem project event writer is required")
	}
	tenantID := actor.TenantID()
	rows, err := tx.QueryContext(ctx, `SELECT a.record_id FROM (
		SELECT record_id FROM record_role_assignments WHERE (tenant_id,project_id,member_id)=($1,$2,$3)
		UNION
		SELECT record_id FROM record_node_assignees WHERE (tenant_id,project_id,member_id)=($1,$2,$3)
	) a WHERE EXISTS (SELECT 1 FROM record_node_attempts n
			WHERE (n.tenant_id, n.project_id, n.record_id) = ($1, $2, a.record_id)
			AND n.current_node_id IS NOT NULL AND n.snapshot->>'state' = 'active')
		ORDER BY a.record_id`, tenantID, projectID, memberID)
	ids, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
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
			record.Revision, err = recordCommandWriter{}.IncrementRecordRevisionTx(ctx, tx, tenantID, projectID, id)
			if err != nil {
				return err
			}
			resource := ProjectEventResource{Type: "work_item", ID: record.ID, Revision: record.Revision}
			if err := events.AppendProjectEvent(ctx, tx, actor, projectID, "work_item.node_confirmations_revoked", resource,
				map[string][]recordNodeAttemptRef{"attempts": attempts}); err != nil {
				return err
			}
		}
	}
	return nil
}
