package definition

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// ProjectMemberDeactivationCleanup leaves the member's assignments intact.
type ProjectMemberDeactivationCleanup interface {
	InvalidateMemberNodeVotes(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error
	ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error
}

// Project removal must also clear state that must not survive a rejoin.
type ProjectMemberWorkItemCleanup interface {
	ProjectMemberDeactivationCleanup
	ClearInactiveMemberAssignments(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error
	ClearMemberRecordRoles(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error
	ClearMemberNodeAssignees(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error
	ClearMemberCommentReactions(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error
}

func (s *Service) ProjectMembers(ctx context.Context, actor definitionbiz.Actor, projectID string) ([]definitionbiz.ProjectMember, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.ProjectMember, error) {
		if _, _, err := projectAccess(ctx, tx, actor, projectID, false); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT pm.member_id, COALESCE(m.name, u.nickname, u.name), pm.role, m.kind,
				m.disabled_at IS NOT NULL OR (u.id IS NOT NULL AND u.status <> 'active')
			FROM project_members pm
			JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
			LEFT JOIN users u ON u.id = m.user_id
			WHERE pm.tenant_id = $1 AND pm.project_id = $2
			ORDER BY COALESCE(m.name, u.nickname, u.name), pm.member_id`, actor.TenantID(), projectID)
		return querySpaceRows(rows, err, func(row scanner) (definitionbiz.ProjectMember, error) {
			var item definitionbiz.ProjectMember
			err := row.Scan(&item.ID, &item.Name, &item.Role, &item.Kind, &item.Disabled)
			return item, err
		})
	})
}

func (s *Service) MemberCandidates(ctx context.Context, actor definitionbiz.Actor, projectID string) ([]definitionbiz.Member, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.Member, error) {
		if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT m.id, COALESCE(m.name, u.nickname, u.name), m.kind
			FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.disabled_at IS NULL AND NOT EXISTS (
				SELECT 1 FROM project_members pm
				WHERE (pm.tenant_id, pm.project_id, pm.member_id) = (m.tenant_id, $2, m.id)
			) ORDER BY COALESCE(m.name, u.nickname, u.name), m.id`, actor.TenantID(), projectID)
		return querySpaceRows(rows, err, func(row scanner) (definitionbiz.Member, error) {
			var item definitionbiz.Member
			err := row.Scan(&item.ID, &item.Name, &item.Kind)
			return item, err
		})
	})
}

func projectRoleRank(role string) int {
	switch role {
	case "viewer":
		return 1
	case "editor":
		return 2
	case "admin":
		return 3
	default:
		return 0
	}
}

func (s *Service) SetProjectMember(ctx context.Context, actor definitionbiz.Actor, projectID, memberID, role string) (definitionbiz.ProjectMember, error) {
	if projectRoleRank(role) == 0 {
		return definitionbiz.ProjectMember{}, invalid("invalid_project_role", "请选择管理员、编辑者或观察者")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectMember, error) {
		return s.setProjectMemberTx(ctx, tx, actor, projectID, memberID, role, false)
	})
}

func (s *Service) setProjectMemberTx(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID, role string, noDowngrade bool) (definitionbiz.ProjectMember, error) {
	if projectRoleRank(role) == 0 {
		return definitionbiz.ProjectMember{}, invalid("invalid_project_role", "请选择管理员、编辑者或观察者")
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return definitionbiz.ProjectMember{}, err
	}
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, true); err != nil {
		return definitionbiz.ProjectMember{}, err
	}
	member, err := s.writeProjectMemberTx(ctx, tx, actor, projectID, memberID, role, noDowngrade)
	if err != nil {
		return definitionbiz.ProjectMember{}, err
	}
	return member, s.closeMemberProjectAccessRequest(ctx, tx, actor, projectID, memberID)
}

// The caller has locked the project and authorized either a direct edit or a specific approval.
func (s *Service) writeProjectMemberTx(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID, role string, noDowngrade bool) (definitionbiz.ProjectMember, error) {
	var member definitionbiz.ProjectMember
	var previousRole sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT m.id, COALESCE(m.name, u.nickname, u.name), pm.role, m.kind,
			u.id IS NOT NULL AND u.status <> 'active'
		FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		LEFT JOIN project_members pm
			ON (pm.tenant_id, pm.project_id, pm.member_id) = (m.tenant_id, $2, m.id)
		WHERE m.tenant_id = $1 AND m.id = $3 AND m.disabled_at IS NULL`, actor.TenantID(), projectID, memberID).
		Scan(&member.ID, &member.Name, &previousRole, &member.Kind, &member.Disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.ProjectMember{}, missing("tenant_member_not_found", "组织成员不存在或无法访问")
	}
	if err != nil {
		return definitionbiz.ProjectMember{}, err
	}
	if previousRole.Valid && (previousRole.String == role || (noDowngrade && projectRoleRank(previousRole.String) >= projectRoleRank(role))) {
		member.Role = previousRole.String
		return member, nil
	}
	member.Role = role
	if previousRole.String == "admin" {
		if err := requireAnotherAdmin(ctx, tx, actor.TenantID(), projectID, memberID); err != nil {
			return definitionbiz.ProjectMember{}, err
		}
	}
	if previousRole.Valid && role == "viewer" {
		if s.projectMemberWorkItemCleanup == nil {
			return definitionbiz.ProjectMember{}, errors.New("definition service has no project member work-item cleanup collaborator")
		}
		if err := s.projectMemberWorkItemCleanup.InvalidateMemberNodeVotes(ctx, tx, actor, projectID, memberID); err != nil {
			return definitionbiz.ProjectMember{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, project_id, member_id) DO UPDATE SET role = excluded.role`,
		actor.TenantID(), projectID, memberID, role)
	if err != nil {
		return definitionbiz.ProjectMember{}, err
	}
	eventType := "project.member_added"
	data := map[string]string{"memberId": memberID, "role": role}
	if previousRole.Valid {
		eventType = "project.member_role_changed"
		data["previousRole"] = previousRole.String
	}
	if err := s.appendProjectEvent(ctx, tx, actor, projectID, eventType,
		eventResource{Type: "project_member", ID: memberID}, data); err != nil {
		return definitionbiz.ProjectMember{}, err
	}
	return member, nil
}

func (s *Service) RemoveProjectMember(ctx context.Context, actor definitionbiz.Actor, projectID, memberID string) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		if _, err := requireConfigAdmin(ctx, tx, actor, projectID, true); err != nil {
			return err
		}
		var previousRole string
		err := tx.QueryRowContext(ctx, `SELECT role FROM project_members
			WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3`,
			actor.TenantID(), projectID, memberID).Scan(&previousRole)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if previousRole == "admin" {
			if err := requireAnotherAdmin(ctx, tx, actor.TenantID(), projectID, memberID); err != nil {
				return err
			}
		}
		var assigned bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_assignees a JOIN records r
			  ON (r.tenant_id, r.project_id, r.id) = (a.tenant_id, a.project_id, a.record_id)
			WHERE a.tenant_id = $1 AND a.project_id = $2 AND a.member_id = $3 AND r.archived_at IS NULL AND r.deleted_at IS NULL
		)`,
			actor.TenantID(), projectID, memberID).Scan(&assigned)
		if err != nil {
			return err
		}
		if assigned {
			return conflict("member_has_assignments", "请先移除或转交该成员名下的工作项指派")
		}
		var soleActiveNodeAssignee bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_node_assignees na
			JOIN records r ON (r.tenant_id, r.project_id, r.id, r.flow_config_revision, r.flow_key) =
				(na.tenant_id, na.project_id, na.record_id, na.flow_config_revision, na.flow_key)
			JOIN record_node_attempts n ON (n.tenant_id, n.project_id, n.record_id, n.node_id)
				= (na.tenant_id, na.project_id, na.record_id, na.node_id)
			WHERE na.tenant_id = $1 AND na.project_id = $2 AND na.member_id = $3
				AND r.archived_at IS NULL AND r.deleted_at IS NULL
				AND n.current_node_id IS NOT NULL AND n.snapshot->>'state' = 'active'
				AND NOT EXISTS (
					SELECT 1 FROM record_node_assignees other
					JOIN project_members pm ON (pm.tenant_id, pm.project_id, pm.member_id) =
						(other.tenant_id, other.project_id, other.member_id)
					JOIN tenant_members member ON (member.tenant_id, member.id) = (pm.tenant_id, pm.member_id)
					LEFT JOIN users u ON u.id = member.user_id
					WHERE (other.tenant_id, other.project_id, other.record_id, other.node_id, other.flow_config_revision, other.flow_key)
						= (na.tenant_id, na.project_id, na.record_id, na.node_id, na.flow_config_revision, na.flow_key)
						AND other.member_id <> na.member_id AND pm.role IN ('admin', 'editor')
						AND member.disabled_at IS NULL AND (member.user_id IS NULL OR u.status = 'active')
						AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted)+`
				)
		)`, actor.TenantID(), projectID, memberID).Scan(&soleActiveNodeAssignee)
		if err != nil {
			return err
		}
		if soleActiveNodeAssignee {
			return conflict("member_has_assignments", "请先移除或转交该成员名下的进行中节点指派")
		}
		if s.projectMemberWorkItemCleanup == nil {
			return errors.New("definition service has no project member work-item cleanup collaborator")
		}
		if err := s.projectMemberWorkItemCleanup.InvalidateMemberNodeVotes(ctx, tx, actor, projectID, memberID); err != nil {
			return err
		}
		if err := s.projectMemberWorkItemCleanup.ClearInactiveMemberAssignments(ctx, tx, actor, projectID, memberID); err != nil {
			return err
		}
		if err := s.projectMemberWorkItemCleanup.ClearMemberRecordRoles(ctx, tx, actor, projectID, memberID); err != nil {
			return err
		}
		if err := s.projectMemberWorkItemCleanup.ClearMemberNodeAssignees(ctx, tx, actor, projectID, memberID); err != nil {
			return err
		}
		if err := s.projectMemberWorkItemCleanup.ClearMemberCommentReactions(ctx, tx, actor.TenantID(), projectID, memberID); err != nil {
			return err
		}
		if err := s.projectMemberWorkItemCleanup.ClearProjectRoleDefaultMember(ctx, tx, actor.TenantID(), projectID, memberID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_members
			WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3`,
			actor.TenantID(), projectID, memberID); err != nil {
			return err
		}
		return s.appendProjectEvent(ctx, tx, actor, projectID, "project.member_removed",
			eventResource{Type: "project_member", ID: memberID}, map[string]string{
				"memberId": memberID, "previousRole": previousRole,
			})
	})
}

// ApplyProjectMemberDeactivation clears project-owned state under the
// identity transaction's existing project lock.
func (s *Service) ApplyProjectMemberDeactivation(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error {
	return ApplyProjectMemberDeactivation(ctx, tx, s.projectMemberWorkItemCleanup, subject, requestID, projectID, memberID)
}

// ApplyProjectMemberDeactivation lets identity perform the same cleanup
// in the caller's transaction without constructing a definition service.
func ApplyProjectMemberDeactivation(ctx context.Context, tx *sql.Tx, cleanup ProjectMemberDeactivationCleanup, subject authz.Subject, requestID, projectID, memberID string) error {
	if cleanup == nil {
		return errors.New("definition service has no project member work-item cleanup collaborator")
	}
	actor := definitionbiz.Actor{Subject: subject, RequestID: requestID}
	if err := cleanup.InvalidateMemberNodeVotes(ctx, tx, actor, projectID, memberID); err != nil {
		return err
	}
	return cleanup.ClearProjectRoleDefaultMember(ctx, tx, actor.TenantID(), projectID, memberID)
}

func requireAnotherAdmin(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	var anotherAdmin bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
		LEFT JOIN users account ON account.id = m.user_id
	WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND pm.member_id <> $3 AND pm.role = 'admin'
		AND m.disabled_at IS NULL AND (m.user_id IS NULL OR account.status = 'active'))`,
		tenantID, projectID, memberID).Scan(&anotherAdmin)
	if err != nil {
		return err
	}
	if !anotherAdmin {
		return conflict("last_project_admin", "项目至少需要保留一位管理员")
	}
	return nil
}
