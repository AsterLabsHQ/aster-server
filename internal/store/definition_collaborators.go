package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

// AppendDefinitionProjectEventTx appends a project-scoped audit and outbox event
// inside the caller's write transaction until eventkit owns project events.
func AppendDefinitionProjectEventTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	return appendEvent(ctx, tx, actor, projectID, eventType, eventResource{Type: resourceType, ID: resourceID, Revision: revision}, data)
}

// ClearInactiveMemberAssignmentsTx clears inactive/deleted record assignments
// for a removed project member and increments affected record revisions inside
// the caller's transaction until workitem extracts.
func ClearInactiveMemberAssignmentsTx(ctx context.Context, tx *sql.Tx, repo *Store, principal Principal, projectID, memberID string) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	type assignmentChange struct {
		id       string
		revision int64
		before   []string
	}
	changes, err := queryRows(ctx, tx, func(row scanner) (assignmentChange, error) {
		var change assignmentChange
		var members []byte
		if err := row.Scan(&change.id, &change.revision, &members); err != nil {
			return assignmentChange{}, err
		}
		if err := json.Unmarshal(members, &change.before); err != nil {
			return assignmentChange{}, err
		}
		return change, nil
	}, `WITH affected AS (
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
	FROM revised JOIN affected USING (id) ORDER BY revised.id`, principal.TenantID, projectID, memberID)
	if err != nil {
		return err
	}
	for _, change := range changes {
		assignees := slices.DeleteFunc(slices.Clone(change.before), func(id string) bool { return id == memberID })
		if err := appendEvent(ctx, tx, principal, projectID, recordAssigneesChangedEvent, recordResource(Record{ID: change.id, Revision: change.revision}),
			map[string][]string{"previousAssigneeIds": change.before, "assigneeIds": assignees}); err != nil {
			return err
		}
	}
	return nil
}

// ClearMemberRecordRolesTx removes a member's record role assignments,
// invalidates active votes, increments revisions, and appends events inside
// the caller's transaction until workitem extracts.
func ClearMemberRecordRolesTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, memberID string) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	return clearMemberRecordRoles(ctx, tx, actor, projectID, memberID)
}

// InvalidateMemberNodeVotesTx invalidates active node votes for a demoted,
// removed, or deactivated project member inside the caller's transaction until
// workitem extracts.
func InvalidateMemberNodeVotesTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, memberID string) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	return invalidateMemberNodeVotes(ctx, tx, actor, projectID, memberID)
}

// ClearProjectRoleDefaultMemberTx removes a member from project role default
// bindings and increments the revision inside the caller's transaction until
// workitem extracts.
func ClearProjectRoleDefaultMemberTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	return clearProjectRoleDefaultMember(ctx, tx, tenantID, projectID, memberID)
}
