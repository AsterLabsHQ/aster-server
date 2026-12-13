package definition

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

const (
	businessLineNodeAdmin      = "admin"
	businessLineNodeSuperAdmin = "super_admin"
	maxBusinessLineNodeGrants  = 200
)

func (s *Service) SpaceBusinessLineNodeGrants(ctx context.Context, actor definitionbiz.Actor, spaceID, lineID string) (definitionbiz.BusinessLineNodeGrants, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.BusinessLineNodeGrants, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		result, err := readBusinessLineNodeGrants(ctx, tx, actor.TenantID(), spaceID, lineID)
		if err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT m.id, COALESCE(m.name, u.nickname, u.name) FROM tenant_members m
			LEFT JOIN users u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.disabled_at IS NULL
			ORDER BY COALESCE(m.name, u.nickname, u.name), m.id`, actor.TenantID())
		result.Candidates, err = querySpaceRows(rows, err, func(row scanner) (definitionbiz.Member, error) {
			var member definitionbiz.Member
			err := row.Scan(&member.ID, &member.Name)
			return member, err
		})
		if err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		return result, nil
	})
}

func (s *Service) ReplaceSpaceBusinessLineNodeGrants(ctx context.Context, actor definitionbiz.Actor, spaceID, lineID string, input definitionbiz.ReplaceBusinessLineNodeGrantsInput) (definitionbiz.BusinessLineNodeGrants, error) {
	input, err := normalizeBusinessLineNodeGrants(input)
	if err != nil {
		return definitionbiz.BusinessLineNodeGrants{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.BusinessLineNodeGrants, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		// The same directory row guards lineage edits, grant edits and node actions.
		var lockedRevision int64
		err := tx.QueryRowContext(ctx, lockBusinessLineDirectoryRevisionSQL, actor.TenantID(), spaceID).Scan(&lockedRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.BusinessLineNodeGrants{}, missingBusinessLine()
		}
		if err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		current, err := readBusinessLineNodeGrants(ctx, tx, actor.TenantID(), spaceID, lineID)
		if err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		if current.Revision != input.Revision {
			return definitionbiz.BusinessLineNodeGrants{}, conflict("stale_business_line_node_grants_revision", "业务线节点授权已更新，请刷新后重试")
		}
		if slices.Equal(current.Grants, input.Grants) {
			return current, nil
		}
		roster, err := json.Marshal(input.Grants)
		if err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		if err := validateBusinessLineNodeGrantMembers(ctx, tx, actor.TenantID(), spaceID, lineID, roster, len(input.Grants)); err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		result := definitionbiz.BusinessLineNodeGrants{Revision: current.Revision + 1, Grants: input.Grants}
		if err := saveBusinessLineNodeGrants(ctx, tx, actor.TenantID(), spaceID, lineID, result.Revision, roster); err != nil {
			return definitionbiz.BusinessLineNodeGrants{}, err
		}
		return result, nil
	})
}

func normalizeBusinessLineNodeGrants(input definitionbiz.ReplaceBusinessLineNodeGrantsInput) (definitionbiz.ReplaceBusinessLineNodeGrantsInput, error) {
	if input.Revision < 0 || input.Grants == nil || len(input.Grants) > maxBusinessLineNodeGrants {
		return definitionbiz.ReplaceBusinessLineNodeGrantsInput{}, invalid("invalid_business_line_node_grants", "须提交业务线节点授权修订和完整名单，每条业务线最多 200 名成员")
	}
	input.Grants = slices.Clone(input.Grants)
	slices.SortFunc(input.Grants, func(a, b definitionbiz.BusinessLineNodeGrant) int {
		return cmp.Compare(a.MemberID, b.MemberID)
	})
	for i, grant := range input.Grants {
		if !configIdentifier.MatchString(grant.MemberID) || (i > 0 && input.Grants[i-1].MemberID == grant.MemberID) ||
			(grant.Role != businessLineNodeAdmin && grant.Role != businessLineNodeSuperAdmin) {
			return definitionbiz.ReplaceBusinessLineNodeGrantsInput{}, invalid("invalid_business_line_node_grants", "每名成员须使用唯一有效的成员标识，权限须为业务线管理员或超级管理员")
		}
	}
	return input, nil
}

func missingBusinessLine() error {
	return missing("business_line_not_found", "业务线不存在或无法访问")
}

func readBusinessLineNodeGrants(ctx context.Context, tx *sql.Tx, tenantID, spaceID, lineID string) (definitionbiz.BusinessLineNodeGrants, error) {
	var result definitionbiz.BusinessLineNodeGrants
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(grants.revision, 0) FROM space_business_lines line
		LEFT JOIN space_business_line_node_grant_revisions grants
			ON (grants.tenant_id, grants.space_id, grants.business_line_id) = (line.tenant_id, line.space_id, line.id)
		WHERE (line.tenant_id, line.space_id, line.id) = ($1, $2, $3)`, tenantID, spaceID, lineID).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.BusinessLineNodeGrants{}, missingBusinessLine()
	}
	if err != nil {
		return definitionbiz.BusinessLineNodeGrants{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT member_id, role, include_descendants FROM space_business_line_node_grants
		WHERE (tenant_id, space_id, business_line_id) = ($1, $2, $3) ORDER BY member_id COLLATE "C"`, tenantID, spaceID, lineID)
	result.Grants, err = querySpaceRows(rows, err, func(row scanner) (definitionbiz.BusinessLineNodeGrant, error) {
		var grant definitionbiz.BusinessLineNodeGrant
		err := row.Scan(&grant.MemberID, &grant.Role, &grant.IncludeDescendants)
		return grant, err
	})
	return result, err
}

func validateBusinessLineNodeGrantMembers(ctx context.Context, tx *sql.Tx, tenantID, spaceID, lineID string, roster []byte, members int) error {
	if members == 0 {
		return nil
	}
	var validCount int
	err := tx.QueryRowContext(ctx, `SELECT count(*)
		FROM jsonb_to_recordset($4::jsonb) AS proposed("memberId" text, role text, "includeDescendants" boolean)
		JOIN tenant_members m ON (m.tenant_id, m.id) = ($1, proposed."memberId")
		LEFT JOIN space_business_line_node_grants existing
			ON (existing.tenant_id, existing.space_id, existing.business_line_id, existing.member_id) = ($1, $2, $3, m.id)
		WHERE m.disabled_at IS NULL OR (existing.role, existing.include_descendants) = (proposed.role, proposed."includeDescendants")`,
		tenantID, spaceID, lineID, string(roster)).Scan(&validCount)
	if err != nil {
		return err
	}
	if validCount != members {
		return invalid("invalid_business_line_node_grants", "新增或变更业务线节点授权时须选择当前组织中启用的成员")
	}
	return nil
}

func saveBusinessLineNodeGrants(ctx context.Context, tx *sql.Tx, tenantID, spaceID, lineID string, revision int64, roster []byte) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_business_line_node_grant_revisions (tenant_id, space_id, business_line_id, revision)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, space_id, business_line_id) DO UPDATE SET revision = excluded.revision`, tenantID, spaceID, lineID, revision); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_business_line_node_grants
		WHERE (tenant_id, space_id, business_line_id) = ($1, $2, $3)`, tenantID, spaceID, lineID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO space_business_line_node_grants
		(tenant_id, space_id, business_line_id, member_id, role, include_descendants)
		SELECT $1, $2, $3, roster."memberId", roster.role, roster."includeDescendants"
		FROM jsonb_to_recordset($4::jsonb) AS roster("memberId" text, role text, "includeDescendants" boolean)`, tenantID, spaceID, lineID, string(roster))
	return err
}
