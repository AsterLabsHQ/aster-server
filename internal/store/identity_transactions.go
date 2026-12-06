package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
)

// SpacePermissionGroupMutations applies identity-owned group changes inside
// the transaction that already locked and authorized the space.
type SpacePermissionGroupMutations interface {
	CreateSpacePermissionGroup(ctx context.Context, scope authz.Context, name string, members, departments []string) (TenantPermissionGroup, error)
	ReplaceSpacePermissionGroup(ctx context.Context, scope authz.Context, before TenantPermissionGroup, name string, active bool, members, departments []string) (TenantPermissionGroup, error)
}

func WithSpacePermissionGroupMutations(mutations SpacePermissionGroupMutations) StoreOption {
	return func(s *Store) { s.spacePermissionGroupMutations = mutations }
}

// ApplyProjectMemberDeactivation clears project-owned state under the
// identity transaction's existing project lock.
func ApplyProjectMemberDeactivation(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error {
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}
	if err := invalidateMemberNodeVotes(ctx, tx, actor, projectID, memberID); err != nil {
		return err
	}
	return clearProjectRoleDefaultMember(ctx, tx, actor.TenantID, projectID, memberID)
}
