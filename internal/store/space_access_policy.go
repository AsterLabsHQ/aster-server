package store

import (
	"context"
	"database/sql"
	"slices"
	"time"
)

const (
	maxSpaceAccessApprovers       = 50
	spaceAccessPolicyUpdatedEvent = "space.access_policy_updated"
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

func (s *Store) ReplaceSpaceAccessPolicy(ctx context.Context, actor Principal, spaceID string, input ReplaceSpaceAccessPolicyInput) (SpaceAccessPolicy, error) {
	if actor.IsApplication() {
		return SpaceAccessPolicy{}, applicationOperationForbidden()
	}
	if input.ExpectedRevision < 0 || input.ApproverMemberIDs == nil || !validSpaceIDs(input.ApproverMemberIDs, maxSpaceAccessApprovers) {
		return SpaceAccessPolicy{}, invalid("invalid_space_access_policy", "请提供当前访问设置修订号和完整的审批人列表，最多 50 个且不得重复")
	}
	approvers := slices.Clone(input.ApproverMemberIDs)
	slices.Sort(approvers)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceAccessPolicy{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return SpaceAccessPolicy{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return SpaceAccessPolicy{}, err
	}
	before, err := readSpaceAccessPolicy(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceAccessPolicy{}, err
	}
	if before.Revision != input.ExpectedRevision {
		return SpaceAccessPolicy{}, staleSpaceAccessPolicy()
	}
	if slices.Equal(before.ApproverMemberIDs, approvers) {
		return before, tx.Commit()
	}
	newApprovers := permissionGroupDifference(approvers, before.ApproverMemberIDs)
	if err := validateSpaceAccessApproverAssignments(ctx, tx, actor.TenantID, spaceID, newApprovers); err != nil {
		return SpaceAccessPolicy{}, err
	}
	after := SpaceAccessPolicy{Revision: before.Revision + 1, ApproverMemberIDs: approvers}
	if err := writeSpaceAccessPolicy(ctx, tx, actor.TenantID, spaceID, after); err != nil {
		return SpaceAccessPolicy{}, err
	}
	if err := appendSpaceConfigEvent(ctx, tx, actor, spaceID, spaceAccessPolicyUpdatedEvent,
		eventResource{Type: "space_access_policy", ID: spaceID, Revision: after.Revision}, nil, time.Now().UTC(),
		map[string]any{"revision": after.Revision}, map[string]any{"revision": after.Revision, "before": before, "after": after}); err != nil {
		return SpaceAccessPolicy{}, err
	}
	return after, tx.Commit()
}

func staleSpaceAccessPolicy() error {
	return conflict("stale_space_access_policy_revision", "空间访问设置已更新，请刷新后重试")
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

func validateSpaceAccessApproverAssignments(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, memberIDs []string) error {
	if len(memberIDs) == 0 {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_effective_members
		WHERE (tenant_id,space_id)=($1,$2) AND member_id=ANY($3::text[])`, tenantID, spaceID, memberIDs).Scan(&count); err != nil {
		return err
	}
	if count != len(memberIDs) {
		return invalid("invalid_space_access_policy", "新增的审批人须为当前空间已启用的成员")
	}
	return nil
}

func writeSpaceAccessPolicy(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, policy SpaceAccessPolicy) error {
	head, err := tx.ExecContext(ctx, `INSERT INTO space_access_policies (tenant_id,space_id,revision) VALUES ($1,$2,$3)
		ON CONFLICT (tenant_id,space_id) DO UPDATE SET revision=EXCLUDED.revision
		WHERE space_access_policies.revision=EXCLUDED.revision-1`, tenantID, spaceID, policy.Revision)
	if err != nil {
		return err
	}
	count, err := head.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return staleSpaceAccessPolicy()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_access_policy_approvers WHERE (tenant_id,space_id)=($1,$2)
		AND member_id <> ALL(COALESCE($3::text[],ARRAY[]::text[]))`, tenantID, spaceID, policy.ApproverMemberIDs); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO space_access_policy_approvers (tenant_id,space_id,member_id)
		SELECT $1,$2,member.id FROM unnest($3::text[]) member(id) ON CONFLICT DO NOTHING`, tenantID, spaceID, policy.ApproverMemberIDs)
	return err
}
