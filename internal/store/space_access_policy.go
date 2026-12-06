package store

import (
	"context"
	"database/sql"
)

type SpaceAccessPolicy struct {
	Revision          int64    `json:"revision"`
	ApproverMemberIDs []string `json:"approverMemberIds"`
}

type ReplaceSpaceAccessPolicyInput struct {
	ExpectedRevision  int64    `json:"expectedRevision"`
	ApproverMemberIDs []string `json:"approverMemberIds"`
}

func (s *Store) SpaceAccessPolicy(ctx context.Context, actor Principal, spaceID string) (SpaceAccessPolicy, error) {
	if actor.IsApplication() {
		return SpaceAccessPolicy{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceAccessPolicy{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return SpaceAccessPolicy{}, err
	}
	policy, err := readSpaceAccessPolicy(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceAccessPolicy{}, err
	}
	return policy, tx.Commit()
}

func readSpaceAccessPolicy(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) (SpaceAccessPolicy, error) {
	policy := SpaceAccessPolicy{ApproverMemberIDs: []string{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM space_access_policies
		WHERE (tenant_id,space_id)=($1,$2)), 0)`, tenantID, spaceID).Scan(&policy.Revision); err != nil || policy.Revision == 0 {
		return policy, err
	}
	approvers, err := queryRows(ctx, tx, scanSpaceAccessApproverID, `SELECT member_id FROM space_access_policy_approvers
		WHERE (tenant_id,space_id)=($1,$2) ORDER BY member_id COLLATE "C"`, tenantID, spaceID)
	if err != nil {
		return SpaceAccessPolicy{}, err
	}
	policy.ApproverMemberIDs = approvers
	return policy, nil
}

func scanSpaceAccessApproverID(row scanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

const activeSpaceAccessApproversSQL = ` FROM space_access_policy_approvers approver
	JOIN active_spaces space ON (space.tenant_id,space.id)=(approver.tenant_id,approver.space_id)
	JOIN space_effective_members member ON (member.tenant_id,member.space_id,member.member_id)=
		(approver.tenant_id,approver.space_id,approver.member_id)
	WHERE (approver.tenant_id,approver.space_id)=($1,$2)`

// The configured roster is durable. Only effective, active space members may
// process an application or receive a new request's notification snapshot.
func loadActiveSpaceAccessApprovers(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) ([]string, error) {
	return queryRows(ctx, tx, scanSpaceAccessApproverID, `SELECT approver.member_id`+activeSpaceAccessApproversSQL+
		` ORDER BY approver.member_id COLLATE "C"`, tenantID, spaceID)
}

func isActiveSpaceAccessApprover(ctx context.Context, tx *sql.Tx, tenantID, spaceID, memberID string) (bool, error) {
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+activeSpaceAccessApproversSQL+` AND approver.member_id=$3)`,
		tenantID, spaceID, memberID).Scan(&allowed)
	return allowed, err
}
