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

// ClearMemberRecordRolesTx removes a project member's record role assignments,
// invalidates active node votes, increments affected record revisions, and
// appends role-change and confirmation-revoked events inside the caller's tx.
func ClearMemberRecordRolesTx(ctx context.Context, tx *sql.Tx, events workitemkit.ProjectEventWriter, actor Actor, projectID, memberID string) error {
	if events == nil {
		return errors.New("workitem project event writer is required")
	}
	changes, err := recordAssignmentWriter{}.RemoveMemberRecordRolesTx(ctx, tx, actor.TenantID(), projectID, memberID)
	if err != nil {
		return err
	}
	for _, item := range changes {
		record := Record{ID: item.RecordID}
		attempts, err := invalidateRecordNodeMemberVotes(ctx, tx, actor.TenantID(), projectID, record.ID, memberID)
		if err != nil {
			return err
		}
		record.Revision, err = recordCommandWriter{}.IncrementRecordRevisionTx(ctx, tx, actor.TenantID(), projectID, record.ID)
		if err != nil {
			return err
		}
		resource := ProjectEventResource{Type: "work_item", ID: record.ID, Revision: record.Revision}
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
