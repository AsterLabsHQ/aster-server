package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
)

// ApplyProjectMemberDeactivation clears project-owned state under the
// identity transaction's existing project lock.
func ApplyProjectMemberDeactivation(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error {
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}
	if err := invalidateMemberNodeVotes(ctx, tx, actor, projectID, memberID); err != nil {
		return err
	}
	return clearProjectRoleDefaultMember(ctx, tx, actor.TenantID, projectID, memberID)
}
