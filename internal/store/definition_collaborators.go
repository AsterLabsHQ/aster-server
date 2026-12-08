package store

import (
	"context"
	"database/sql"
)

// AppendDefinitionProjectEventTx appends a project-scoped audit and outbox event
// inside the caller's write transaction until eventkit owns project events.
func AppendDefinitionProjectEventTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	return appendEvent(ctx, tx, actor, projectID, eventType, eventResource{Type: resourceType, ID: resourceID, Revision: revision}, data)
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
