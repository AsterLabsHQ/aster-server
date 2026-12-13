package identity

import (
	"cmp"
	"context"
	"database/sql"
	"maps"
	"slices"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	maxOrganizationReportingLines = 10000
	maxOrganizationReportingHops  = 32
)

func normalizeOrganizationReportingLines(input *[]identitybiz.OrganizationReportingLine) ([]identitybiz.OrganizationReportingLine, error) {
	if input == nil {
		return nil, nil
	}
	if len(*input) > maxOrganizationReportingLines {
		return nil, invalidOrganizationReportingLines("目录最多包含 10000 条汇报关系")
	}
	lines := sliceOrEmpty(slices.Clone(*input))
	slices.SortFunc(lines, func(a, b identitybiz.OrganizationReportingLine) int { return cmp.Compare(a.MemberID, b.MemberID) })
	managers := make(map[string]string, len(lines))
	reports := make(map[string][]string)
	for _, line := range lines {
		if !configIdentifier.MatchString(line.MemberID) || !configIdentifier.MatchString(line.ManagerID) || line.MemberID == line.ManagerID ||
			managers[line.MemberID] != "" {
			return nil, invalidOrganizationReportingLines("每位成员只能指定一位有效的直属上级，成员不能向自己汇报")
		}
		managers[line.MemberID] = line.ManagerID
		reports[line.ManagerID] = append(reports[line.ManagerID], line.MemberID)
	}
	var level []string
	for managerID := range reports {
		if managers[managerID] == "" {
			level = append(level, reports[managerID]...)
		}
	}
	visited := 0
	for hops := 1; len(level) > 0; hops++ {
		if hops > maxOrganizationReportingHops {
			return nil, invalidOrganizationReportingLines("汇报关系最多延伸 32 级")
		}
		visited += len(level)
		var next []string
		for _, memberID := range level {
			next = append(next, reports[memberID]...)
		}
		level = next
	}
	if visited != len(lines) {
		return nil, invalidOrganizationReportingLines("汇报关系不能成环")
	}
	return lines, nil
}

func invalidOrganizationReportingLines(message string) error {
	return invalid("invalid_organization_reporting_lines", message)
}

func readOrganizationReportingLines(ctx context.Context, tx *sql.Tx, tenantID string) ([]identitybiz.OrganizationReportingLine, error) {
	rows, err := tx.QueryContext(ctx, `SELECT member_id, manager_id FROM tenant_member_reporting_lines WHERE tenant_id=$1 ORDER BY member_id COLLATE "C"`, tenantID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (identitybiz.OrganizationReportingLine, error) {
		var line identitybiz.OrganizationReportingLine
		err := row.Scan(&line.MemberID, &line.ManagerID)
		return line, err
	})
}

func validateOrganizationReportingMembers(ctx context.Context, tx *sql.Tx, tenantID string, previous, desired []identitybiz.OrganizationReportingLine) error {
	oldManagers := indexBy(previous, func(line identitybiz.OrganizationReportingLine) string { return line.MemberID })
	activeRequired := make(map[string]bool)
	for _, line := range desired {
		// Keep unchanged links to disabled members for directory administrators.
		// Permission evaluation separately checks the live status of each endpoint.
		if oldManagers[line.MemberID].ManagerID != line.ManagerID {
			activeRequired[line.MemberID] = true
			activeRequired[line.ManagerID] = true
		}
	}
	if len(activeRequired) == 0 {
		return nil
	}
	ids := slices.Sorted(maps.Keys(activeRequired))
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_members WHERE tenant_id=$1 AND id=ANY($2::text[]) AND disabled_at IS NULL`,
		tenantID, ids).Scan(&count); err != nil {
		return err
	}
	if count != len(ids) {
		return invalidOrganizationReportingLines("新增或修改汇报关系时，双方都须是当前租户的已启用成员")
	}
	return nil
}

func lockOrganizationReportingProjects(ctx context.Context, tx *sql.Tx, tenantID string) error {
	// Reporting permissions can change in any project. Release all acquired locks
	// and retry if an existing project writer is holding a conflicting lock.
	rows, err := tx.QueryContext(ctx, `SELECT project.id FROM projects project WHERE project.tenant_id=$1
		ORDER BY project.id COLLATE "C" FOR UPDATE OF project NOWAIT`, tenantID)
	if err != nil {
		return organizationDirectoryLockError(err)
	}
	_, err = platformdb.ScanRows(rows, scanOrganizationScopeID)
	return organizationDirectoryLockError(err)
}

func saveOrganizationReportingLines(ctx context.Context, tx *sql.Tx, tenantID, snapshot string) error {
	// The deleted members are disjoint from the inserted or updated members.
	_, err := tx.ExecContext(ctx, `WITH desired AS MATERIALIZED (
		SELECT "memberId" AS member_id, "managerId" AS manager_id
		FROM jsonb_to_recordset($2::jsonb->'reportingLines') AS line("memberId" text, "managerId" text)
	), removed AS (
		DELETE FROM tenant_member_reporting_lines reporting WHERE reporting.tenant_id=$1 AND NOT EXISTS (
			SELECT 1 FROM desired WHERE desired.member_id=reporting.member_id)
	)
	INSERT INTO tenant_member_reporting_lines (tenant_id,member_id,manager_id)
	SELECT $1,member_id,manager_id FROM desired
	ON CONFLICT (tenant_id,member_id) DO UPDATE SET manager_id=EXCLUDED.manager_id
	WHERE tenant_member_reporting_lines.manager_id IS DISTINCT FROM EXCLUDED.manager_id`, tenantID, snapshot)
	return err
}
