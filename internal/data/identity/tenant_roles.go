package identity

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

const (
	tenantRoleOwner  = "owner"
	tenantRoleAdmin  = "admin"
	tenantRoleMember = "member"
)

func tenantOwnerRequired() error {
	return errs.Forbidden("tenant_owner_required", "需要组织所有者权限")
}

func requireTenantOwner(ctx context.Context, tx *sql.Tx, actor authz.Subject) error {
	if actor.Kind() != authz.Member {
		return tenantOwnerRequired()
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id,m.id)=(a.tenant_id,a.member_id)
		JOIN users u ON u.id=m.user_id
		WHERE (a.tenant_id,a.member_id)=($1,$2) AND a.role='owner'
		AND m.kind='human' AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status='active'
	)`, actor.TenantID(), actor.MemberID()).Scan(&allowed)
	if err == nil && !allowed {
		return tenantOwnerRequired()
	}
	return err
}

// The caller holds the exclusive tenant directory lock across the check and update.
func requireAnotherTenantOwner(ctx context.Context, tx *sql.Tx, tenantID, memberID string) error {
	var another bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id,m.id)=(a.tenant_id,a.member_id)
		JOIN users u ON u.id=m.user_id
		WHERE a.tenant_id=$1 AND a.member_id<>$2 AND a.role='owner'
		AND m.kind='human' AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status='active'
	)`, tenantID, memberID).Scan(&another)
	if err == nil && !another {
		return conflict("last_tenant_owner", "组织至少需要保留一位有效的所有者")
	}
	return err
}

// Lock both identities in the directory's member-first, account-second order.
func lockTenantRoleAccounts(ctx context.Context, tx *sql.Tx, tenantID, actorID, targetID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT m.id FROM tenant_members m
		WHERE m.tenant_id=$1 AND m.id IN ($2,$3) ORDER BY m.id COLLATE "C" FOR NO KEY UPDATE OF m`,
		tenantID, actorID, targetID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `SELECT u.id FROM users u
		WHERE u.id IN (SELECT m.user_id FROM tenant_members m WHERE m.tenant_id=$1 AND m.id IN ($2,$3))
		ORDER BY u.id FOR NO KEY UPDATE OF u`, tenantID, actorID, targetID)
	return err
}

// SetTenantMemberRole requires a current owner with recent authentication.
func (s *Service) SetTenantMemberRole(ctx context.Context, actor authz.Subject, requestID, memberID, role, sessionToken string) (identitybiz.TenantMember, error) {
	if role != tenantRoleOwner && role != tenantRoleAdmin && role != tenantRoleMember {
		return identitybiz.TenantMember{}, invalid("invalid_tenant_role", "组织角色须为 owner、admin 或 member")
	}
	if actor.Kind() != authz.Member {
		return identitybiz.TenantMember{}, tenantOwnerRequired()
	}
	tenantID := actor.TenantID()
	var result identitybiz.TenantMember
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		if err := lockTenantRoleAccounts(ctx, tx, tenantID, actor.MemberID(), memberID); err != nil {
			return err
		}
		if err := requireTenantOwner(ctx, tx, actor); err != nil {
			return err
		}
		if err := RequireRecentMemberSession(ctx, tx, tenantID, actor.MemberID(), sessionToken); err != nil {
			return err
		}
		member, err := loadTenantDirectoryMember(ctx, tx, tenantID, memberID)
		if err != nil {
			return err
		}
		if member.TenantRole == role {
			result = member
			return nil
		}
		if member.TenantRole == tenantRoleOwner {
			if err := requireAnotherTenantOwner(ctx, tx, tenantID, memberID); err != nil {
				return err
			}
			if err := removeEmergencyOwnerTx(ctx, tx, tenantID, memberID); err != nil {
				return err
			}
		}
		if role != tenantRoleMember {
			if err := requireEligibleTenantRoleTarget(ctx, tx, member, role); err != nil {
				return err
			}
		}
		if err := writeTenantMemberRole(ctx, tx, tenantID, memberID, role); err != nil {
			return err
		}
		member, err = loadTenantDirectoryMember(ctx, tx, tenantID, memberID)
		if err != nil {
			return err
		}
		if err := appendTenantMemberAudit(ctx, tx, actor, requestID, member, "role_changed", []string{"tenantRole"}); err != nil {
			return err
		}
		result = member
		return nil
	})
	return result, err
}

func requireEligibleTenantRoleTarget(ctx context.Context, tx *sql.Tx, member identitybiz.TenantMember, role string) error {
	if role == tenantRoleOwner && member.Kind != MemberKindHuman {
		return conflict("owner_requires_human_member", "组织所有者须为人类成员")
	}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT `+tenantMemberActiveSQL, member.TenantID, member.ID).Scan(&active)
	if err == nil && !active {
		return conflict("tenant_member_inactive", "请先启用成员及其账号")
	}
	return err
}

func writeTenantMemberRole(ctx context.Context, tx *sql.Tx, tenantID, memberID, role string) error {
	var err error
	if role == tenantRoleMember {
		_, err = tx.ExecContext(ctx, `DELETE FROM tenant_admins WHERE (tenant_id,member_id)=($1,$2)`, tenantID, memberID)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,$2,$3)
			ON CONFLICT (tenant_id,member_id) DO UPDATE SET role=excluded.role`, tenantID, memberID, role)
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tenant_members SET revision=revision+1,
		updated_at=GREATEST(statement_timestamp(),updated_at,created_at) WHERE (tenant_id,id)=($1,$2)`, tenantID, memberID)
	return err
}
