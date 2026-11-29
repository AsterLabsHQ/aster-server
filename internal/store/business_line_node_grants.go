package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const (
	businessLineNodeAdmin      = "admin"
	businessLineNodeSuperAdmin = "super_admin"
	maxBusinessLineNodeGrants  = 200
)

type BusinessLineNodeGrant struct {
	MemberID           string `json:"memberId"`
	Role               string `json:"role"`
	IncludeDescendants bool   `json:"includeDescendants"`
}

type BusinessLineNodeGrants struct {
	Revision   int64                   `json:"revision"`
	Grants     []BusinessLineNodeGrant `json:"grants"`
	Candidates []Member                `json:"candidates,omitempty"`
}

type ReplaceBusinessLineNodeGrantsInput struct {
	Revision int64                   `json:"revision"`
	Grants   []BusinessLineNodeGrant `json:"grants"`
}

func (s *Store) SpaceBusinessLineNodeGrants(ctx context.Context, actor Principal, spaceID, lineID string) (BusinessLineNodeGrants, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return BusinessLineNodeGrants{}, err
	}
	result, err := readBusinessLineNodeGrants(ctx, tx, actor.TenantID, spaceID, lineID)
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	result.Candidates, err = queryRows(ctx, tx, scanMember, `SELECT m.id, COALESCE(m.display_name, u.display_name) FROM tenant_members m
		LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.disabled_at IS NULL
		ORDER BY COALESCE(m.display_name, u.display_name), m.id`, actor.TenantID)
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	return result, tx.Commit()
}

func (s *Store) ReplaceSpaceBusinessLineNodeGrants(ctx context.Context, actor Principal, spaceID, lineID string, input ReplaceBusinessLineNodeGrantsInput) (BusinessLineNodeGrants, error) {
	input, err := normalizeBusinessLineNodeGrants(input)
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return BusinessLineNodeGrants{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return BusinessLineNodeGrants{}, err
	}

	// The same directory row guards lineage edits, grant edits and node actions.
	var lockedRevision int64
	err = tx.QueryRowContext(ctx, businessLineDirectoryRevisionSQL+` FOR UPDATE`, actor.TenantID, spaceID).Scan(&lockedRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return BusinessLineNodeGrants{}, missingBusinessLine()
	}
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	current, err := readBusinessLineNodeGrants(ctx, tx, actor.TenantID, spaceID, lineID)
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	if current.Revision != input.Revision {
		return BusinessLineNodeGrants{}, conflict("stale_business_line_node_grants_revision", "业务线节点授权已更新，请刷新后重试")
	}
	if slices.Equal(current.Grants, input.Grants) {
		return current, tx.Commit()
	}
	roster, err := json.Marshal(input.Grants)
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	if err := validateBusinessLineNodeGrantMembers(ctx, tx, actor.TenantID, spaceID, lineID, roster, len(input.Grants)); err != nil {
		return BusinessLineNodeGrants{}, err
	}
	result := BusinessLineNodeGrants{Revision: current.Revision + 1, Grants: input.Grants}
	if err := saveBusinessLineNodeGrants(ctx, tx, actor.TenantID, spaceID, lineID, result.Revision, roster); err != nil {
		return BusinessLineNodeGrants{}, err
	}
	if err := tx.Commit(); err != nil {
		return BusinessLineNodeGrants{}, err
	}
	return result, nil
}

func normalizeBusinessLineNodeGrants(input ReplaceBusinessLineNodeGrantsInput) (ReplaceBusinessLineNodeGrantsInput, error) {
	if input.Revision < 0 || input.Grants == nil || len(input.Grants) > maxBusinessLineNodeGrants {
		return ReplaceBusinessLineNodeGrantsInput{}, invalid("invalid_business_line_node_grants", "须提交业务线节点授权修订和完整名单，每条业务线最多 200 名成员")
	}
	input.Grants = slices.Clone(input.Grants)
	slices.SortFunc(input.Grants, func(a, b BusinessLineNodeGrant) int {
		return cmp.Compare(a.MemberID, b.MemberID)
	})
	for i, grant := range input.Grants {
		if !configIdentifier.MatchString(grant.MemberID) || (i > 0 && input.Grants[i-1].MemberID == grant.MemberID) ||
			(grant.Role != businessLineNodeAdmin && grant.Role != businessLineNodeSuperAdmin) {
			return ReplaceBusinessLineNodeGrantsInput{}, invalid("invalid_business_line_node_grants", "每名成员须使用唯一有效的成员标识，权限须为业务线管理员或超级管理员")
		}
	}
	return input, nil
}

func missingBusinessLine() error {
	return missing("business_line_not_found", "业务线不存在或无法访问")
}

func readBusinessLineNodeGrants(ctx context.Context, tx *sql.Tx, tenantID, spaceID, lineID string) (BusinessLineNodeGrants, error) {
	var result BusinessLineNodeGrants
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(grants.revision, 0) FROM space_business_lines line
		LEFT JOIN space_business_line_node_grant_revisions grants
			ON (grants.tenant_id, grants.space_id, grants.business_line_id) = (line.tenant_id, line.space_id, line.id)
		WHERE (line.tenant_id, line.space_id, line.id) = ($1, $2, $3)`, tenantID, spaceID, lineID).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return BusinessLineNodeGrants{}, missingBusinessLine()
	}
	if err != nil {
		return BusinessLineNodeGrants{}, err
	}
	result.Grants, err = queryRows(ctx, tx, func(row scanner) (BusinessLineNodeGrant, error) {
		var grant BusinessLineNodeGrant
		err := row.Scan(&grant.MemberID, &grant.Role, &grant.IncludeDescendants)
		return grant, err
	}, `SELECT member_id, role, include_descendants FROM space_business_line_node_grants
		WHERE (tenant_id, space_id, business_line_id) = ($1, $2, $3) ORDER BY member_id COLLATE "C"`, tenantID, spaceID, lineID)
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

func resolveBusinessLineNodeGrant(ctx context.Context, access recordAccess, record Record) (string, error) {
	if record.BusinessLineID == "" || record.ArchivedAt != nil || (!access.admin && !access.projectEditor) || access.actor.IsApplication() {
		return "", nil
	}
	if access.writing {
		// Project writes already hold the project lock. Lock only the directory
		// row here so a grant revocation or lineage update serializes with use.
		var revision int64
		err := access.tx.QueryRowContext(ctx, `SELECT directory.revision FROM space_business_line_directories directory
			JOIN projects project ON (project.tenant_id, project.space_id) = (directory.tenant_id, directory.space_id)
			WHERE (project.tenant_id, project.id) = ($1, $2) FOR SHARE OF directory`, access.actor.TenantID, access.projectID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}
	var role string
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(space_id, id, parent_id, active, depth) AS (
		SELECT line.space_id, line.id, line.parent_id, line.active, 1
		FROM records record
		JOIN projects project ON (project.tenant_id, project.id, project.space_id)
			= (record.tenant_id, record.project_id, record.business_line_space_id)
		JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id)
			= (record.tenant_id, project.space_id, record.business_line_id)
		WHERE (record.tenant_id, record.project_id, record.id, record.business_line_id) = ($1, $2, $3, $4)
			AND record.archived_at IS NULL
		UNION ALL
		SELECT parent.space_id, parent.id, parent.parent_id, parent.active, child.depth + 1
		FROM ancestors child
		JOIN space_business_lines parent ON (parent.tenant_id, parent.space_id, parent.id) = ($1, child.space_id, child.parent_id)
		WHERE child.depth < $6
	)
	SELECT COALESCE((
		SELECT grant_entry.role FROM ancestors line
		JOIN space_business_line_node_grants grant_entry ON (grant_entry.tenant_id, grant_entry.space_id, grant_entry.business_line_id, grant_entry.member_id)
			= ($1, line.space_id, line.id, $5)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (grant_entry.tenant_id, grant_entry.member_id)
		WHERE (line.depth = 1 OR grant_entry.include_descendants) AND member.disabled_at IS NULL
			AND (SELECT bool_and(active) AND bool_or(parent_id IS NULL) FROM ancestors)
		ORDER BY (grant_entry.role = 'super_admin') DESC LIMIT 1
	), '')`, access.actor.TenantID, access.projectID, record.ID, record.BusinessLineID, access.memberID(), maxBusinessLineDepth).Scan(&role)
	return role, err
}
