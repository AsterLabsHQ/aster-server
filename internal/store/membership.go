package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type ProjectMember struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

const tenantMemberQuery = `SELECT m.id, COALESCE(m.display_name, u.display_name)
	FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
	WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL`

func (s *Store) Me(ctx context.Context, principal Principal) (Member, error) {
	if principal.IsApplication() {
		return Member{}, applicationOperationForbidden()
	}
	member, err := scanMember(s.db.QueryRowContext(ctx, tenantMemberQuery, principal.TenantID, principal.MemberID))
	if errors.Is(err, sql.ErrNoRows) {
		return Member{}, &Error{Code: "tenant_membership_required", Message: "需要组织成员权限", Status: 403}
	}
	return member, err
}

func (s *Store) ProjectMembers(ctx context.Context, principal Principal, projectID string) ([]ProjectMember, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, _, err := projectAccess(ctx, tx, principal, projectID, false); err != nil {
		return nil, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (ProjectMember, error) {
		var item ProjectMember
		err := row.Scan(&item.ID, &item.Name, &item.Role)
		return item, err
	}, `SELECT pm.member_id, COALESCE(m.display_name, u.display_name), pm.role
		FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE pm.tenant_id = $1 AND pm.project_id = $2
		ORDER BY COALESCE(m.display_name, u.display_name), pm.member_id`, principal.TenantID, projectID)
	if err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

func (s *Store) MemberCandidates(ctx context.Context, principal Principal, projectID string) ([]Member, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireConfigAdmin(ctx, tx, principal, projectID, false); err != nil {
		return nil, err
	}
	items, err := queryRows(ctx, tx, scanMember, `SELECT m.id, COALESCE(m.display_name, u.display_name)
		FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.disabled_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM project_members pm
			WHERE (pm.tenant_id, pm.project_id, pm.member_id) = (m.tenant_id, $2, m.id)
		) ORDER BY COALESCE(m.display_name, u.display_name), m.id`, principal.TenantID, projectID)
	if err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

func (s *Store) SetProjectMember(ctx context.Context, principal Principal, projectID, memberID, role string) (ProjectMember, error) {
	switch role {
	case "admin", "editor", "viewer":
	default:
		return ProjectMember{}, invalid("invalid_project_role", "请选择管理员、编辑者或观察者")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectMember{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, principal.TenantID, false); err != nil {
		return ProjectMember{}, err
	}
	if _, err := requireConfigAdmin(ctx, tx, principal, projectID, true); err != nil {
		return ProjectMember{}, err
	}
	var member ProjectMember
	var previousRole sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT m.id, COALESCE(m.display_name, u.display_name), pm.role
		FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		LEFT JOIN project_members pm
			ON (pm.tenant_id, pm.project_id, pm.member_id) = (m.tenant_id, $2, m.id)
		WHERE m.tenant_id = $1 AND m.id = $3 AND m.disabled_at IS NULL`, principal.TenantID, projectID, memberID).
		Scan(&member.ID, &member.Name, &previousRole)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectMember{}, missing("tenant_member_not_found", "组织成员不存在或无法访问")
	}
	if err != nil {
		return ProjectMember{}, err
	}
	member.Role = role
	if previousRole.Valid && previousRole.String == role {
		return member, tx.Commit()
	}
	if previousRole.String == "admin" {
		if err := requireAnotherAdmin(ctx, tx, principal.TenantID, projectID, memberID); err != nil {
			return ProjectMember{}, err
		}
	}
	if previousRole.Valid && role == "viewer" {
		if err := invalidateMemberNodeVotes(ctx, tx, principal, projectID, memberID); err != nil {
			return ProjectMember{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, project_id, member_id) DO UPDATE SET role = excluded.role`,
		principal.TenantID, projectID, memberID, role)
	if err != nil {
		return ProjectMember{}, err
	}
	eventType := "project.member_added"
	data := map[string]string{"memberId": memberID, "role": role}
	if previousRole.Valid {
		eventType = "project.member_role_changed"
		data["previousRole"] = previousRole.String
	}
	if err := appendEvent(ctx, tx, principal, projectID, eventType,
		eventResource{Type: "project_member", ID: memberID}, data); err != nil {
		return ProjectMember{}, err
	}
	return member, tx.Commit()
}

func (s *Store) RemoveProjectMember(ctx context.Context, principal Principal, projectID, memberID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, principal.TenantID, false); err != nil {
		return err
	}
	if _, err := requireConfigAdmin(ctx, tx, principal, projectID, true); err != nil {
		return err
	}
	var previousRole string
	err = tx.QueryRowContext(ctx, `SELECT role FROM project_members
		WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3`,
		principal.TenantID, projectID, memberID).Scan(&previousRole)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if previousRole == "admin" {
		if err := requireAnotherAdmin(ctx, tx, principal.TenantID, projectID, memberID); err != nil {
			return err
		}
	}
	var assigned bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_assignees a JOIN records r
		  ON (r.tenant_id, r.project_id, r.id) = (a.tenant_id, a.project_id, a.record_id)
		WHERE a.tenant_id = $1 AND a.project_id = $2 AND a.member_id = $3 AND r.archived_at IS NULL AND r.deleted_at IS NULL
	)`,
		principal.TenantID, projectID, memberID).Scan(&assigned)
	if err != nil {
		return err
	}
	if assigned {
		return conflict("member_has_assignments", "请先移除或转交该成员名下的工作项指派")
	}
	if err := clearInactiveMemberAssignments(ctx, tx, principal, projectID, memberID); err != nil {
		return err
	}
	if err := clearMemberRecordRoles(ctx, tx, principal, projectID, memberID); err != nil {
		return err
	}
	if err := invalidateMemberNodeVotes(ctx, tx, principal, projectID, memberID); err != nil {
		return err
	}
	if err := clearProjectRoleDefaultMember(ctx, tx, principal.TenantID, projectID, memberID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_members
		WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3`,
		principal.TenantID, projectID, memberID); err != nil {
		return err
	}
	if err := appendEvent(ctx, tx, principal, projectID, "project.member_removed",
		eventResource{Type: "project_member", ID: memberID}, map[string]string{
			"memberId": memberID, "previousRole": previousRole,
		}); err != nil {
		return err
	}
	return tx.Commit()
}

func clearInactiveMemberAssignments(ctx context.Context, tx *sql.Tx, principal Principal, projectID, memberID string) error {
	type assignmentChange struct {
		id       string
		revision int64
		isTask   bool
		before   []string
	}
	changes, err := queryRows(ctx, tx, func(row scanner) (assignmentChange, error) {
		var change assignmentChange
		var members []byte
		if err := row.Scan(&change.id, &change.revision, &change.isTask, &members); err != nil {
			return assignmentChange{}, err
		}
		if err := json.Unmarshal(members, &change.before); err != nil {
			return assignmentChange{}, err
		}
		return change, nil
	}, `WITH affected AS (
		SELECT r.id, t.id IS NOT NULL AS is_task, (
			SELECT jsonb_agg(m.member_id ORDER BY m.member_id) FROM record_assignees m
			WHERE (m.tenant_id, m.project_id, m.record_id) = (r.tenant_id, r.project_id, r.id)
		) AS assignees
		FROM record_assignees a
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = (a.tenant_id, a.project_id, a.record_id)
		LEFT JOIN tasks t ON (t.tenant_id, t.project_id, t.id) = (r.tenant_id, r.project_id, r.id)
		WHERE a.tenant_id = $1 AND a.project_id = $2 AND a.member_id = $3 AND (r.archived_at IS NOT NULL OR r.deleted_at IS NOT NULL)
	), deleted AS (
		DELETE FROM record_assignees a USING affected
		WHERE a.tenant_id = $1 AND a.project_id = $2 AND a.member_id = $3 AND a.record_id = affected.id
		RETURNING a.record_id
	), revised AS (
		UPDATE records r SET revision = revision + 1 FROM deleted
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = deleted.record_id RETURNING r.id, r.revision
	)
	SELECT revised.id, revised.revision, affected.is_task, affected.assignees
	FROM revised JOIN affected USING (id) ORDER BY revised.id`, principal.TenantID, projectID, memberID)
	if err != nil {
		return err
	}
	for _, change := range changes {
		eventType := "work_item.assignees_changed"
		if change.isTask {
			eventType = "task.assignees_changed"
		}
		assignees := slices.DeleteFunc(slices.Clone(change.before), func(id string) bool { return id == memberID })
		if err := appendEvent(ctx, tx, principal, projectID, eventType, recordResource(Record{ID: change.id, Revision: change.revision}),
			map[string][]string{"previousAssigneeIds": change.before, "assigneeIds": assignees}); err != nil {
			return err
		}
	}
	return nil
}

func requireAnotherAdmin(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	var anotherAdmin bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
		WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND pm.member_id <> $3 AND pm.role = 'admin'
		AND m.disabled_at IS NULL)`,
		tenantID, projectID, memberID).Scan(&anotherAdmin)
	if err != nil {
		return err
	}
	if !anotherAdmin {
		return conflict("last_project_admin", "项目至少需要保留一位管理员")
	}
	return nil
}
