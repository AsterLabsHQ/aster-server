package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// requireConfigAdmin requires a direct project administrator for commands
// such as membership, application grants and cross-space operations.
func requireConfigAdmin(ctx context.Context, tx *sql.Tx, principal Principal, projectID string, write bool) (int64, error) {
	_, revision, role, err := projectAccessWithRole(ctx, tx, principal, projectID, write)
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
	}
	return revision, nil
}

// manageProjectConfiguration grants project and space administrators authority
// over this project's configuration. memberRole remains the actor's actual
// project role for callers that also need to enforce work item access.
func manageProjectConfiguration(ctx context.Context, tx *sql.Tx, principal Principal, projectID string, write bool) (revision int64, memberRole string, err error) {
	scope, err := recordAuthorizationContext(tx, principal, projectID, "project_definition.manage")
	if err != nil {
		return 0, "", err
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, principal.TenantID, false); err != nil {
			return 0, "", err
		}
	}
	const query = `SELECT COALESCE(p.current_config_revision, 0), p.space_id, COALESCE(m.role, ''), COALESCE(s.role, '')
		FROM projects p
		JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(p.tenant_id,$2)
		LEFT JOIN project_members m ON (m.tenant_id,m.project_id,m.member_id)=(p.tenant_id,p.id,tm.id)
		LEFT JOIN space_effective_members s ON (s.tenant_id,s.space_id,s.member_id)=(p.tenant_id,p.space_id,tm.id)
		WHERE (p.tenant_id,p.id)=($1,$3) AND project_scope_is_active(p.tenant_id,p.id)
		AND (m.role IS NOT NULL OR s.role = 'admin') AND ` + tenantMemberActiveSQL
	var spaceID, projectRole string
	read := func(lock bool) error {
		statement := query
		if lock {
			statement += " FOR UPDATE OF p"
		}
		err := scope.Transaction().QueryRowContext(ctx, statement, scope.Subject().TenantID(), scope.Subject().MemberID(), scope.ProjectID()).
			Scan(&revision, &spaceID, &memberRole, &projectRole)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("project_not_found", "项目不存在或无法访问")
		}
		return err
	}
	if err := read(write); err != nil {
		return 0, "", err
	}
	if write {
		if err := read(false); err != nil {
			return 0, "", err
		}
		if memberRole != "admin" && projectRole == "admin" {
			// Hold the home space after the project to serialize changes to
			// effective space membership with this mutation.
			if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
				principal.TenantID, spaceID).Scan(&spaceID); err != nil {
				return 0, "", err
			}
			if err := read(false); err != nil {
				return 0, "", err
			}
		}
	}
	if memberRole != "admin" && projectRole != "admin" {
		return 0, "", &Error{Code: "project_admin_required", Message: "需要项目或空间管理员权限", Status: 403}
	}
	return revision, memberRole, nil
}

func readConfig(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (ProjectConfig, error) {
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return ProjectConfig{}, err
	}
	modules, err := loadProjectModules(ctx, tx, tenantID, projectID)
	if err != nil {
		return ProjectConfig{}, err
	}
	relations, err := queryRows(ctx, tx, scanRelation, `SELECT `+relationColumns+
		` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY id`, tenantID, projectID)
	if err != nil {
		return ProjectConfig{}, err
	}
	taskTemplates, err := loadTaskTemplates(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return ProjectConfig{}, err
	}
	var automationTemplates []AutomationTemplate
	var numberSeries []RecordNumberSeries
	if revision > 0 {
		var automationJSON, numberSeriesJSON []byte
		if err := tx.QueryRowContext(ctx, `SELECT snapshot->'automationTemplates', snapshot->'recordNumberSeries' FROM project_config_revisions
			WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`, tenantID, projectID, revision).
			Scan(&automationJSON, &numberSeriesJSON); err != nil {
			return ProjectConfig{}, err
		}
		if len(automationJSON) > 0 {
			if err := json.Unmarshal(automationJSON, &automationTemplates); err != nil {
				return ProjectConfig{}, err
			}
		}
		if len(numberSeriesJSON) > 0 {
			if err := json.Unmarshal(numberSeriesJSON, &numberSeries); err != nil {
				return ProjectConfig{}, err
			}
		}
	}
	return ProjectConfig{Revision: revision, Types: types, Modules: modules, Relations: relations, TaskTemplates: taskTemplates, AutomationTemplates: automationTemplates,
		RecordNumberSeries: numberSeries}, nil
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, principal Principal) error {
	if principal.IsApplication() {
		return applicationOperationForbidden()
	}
	active, err := tenantMemberActive(ctx, tx, principal.TenantID, principal.MemberID)
	if err == nil && !active {
		return tenantMembershipRequired()
	}
	return err
}

func tenantMembershipRequired() error {
	return &Error{Code: "tenant_membership_required", Message: "需要组织成员权限", Status: 403}
}
