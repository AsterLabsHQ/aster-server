package store

import (
	"context"
	"database/sql"
	"slices"
)

type crossProjectRecordAccess struct {
	access   recordAccess
	revision int64
	canEdit  bool
}

func authorizeCrossProjectRecordSources(ctx context.Context, tx *sql.Tx, actor Principal, projects []CrossRecordProjectQuery) ([]crossProjectRecordAccess, error) {
	projectIDs := make([]string, len(projects))
	for i, project := range projects {
		projectIDs[i] = project.ProjectID
	}
	const selectProjects = `SELECT p.id, COALESCE(p.current_config_revision, 0), grant_row.role
		FROM unnest($3::text[]) WITH ORDINALITY requested(id, position)
		JOIN active_projects p ON (p.tenant_id, p.id) = ($1, requested.id) `
	const memberGrants = `JOIN project_members grant_row ON (grant_row.tenant_id, grant_row.project_id, grant_row.member_id) = (p.tenant_id, p.id, $2)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (grant_row.tenant_id, grant_row.member_id)
		WHERE member.disabled_at IS NULL`
	const applicationGrants = `JOIN application_project_grants grant_row
		ON (grant_row.tenant_id, grant_row.project_id, grant_row.installation_id) = (p.tenant_id, p.id, $2)`
	grants, subjectID := memberGrants, actor.MemberID
	application := actor.IsApplication()
	canWriteScope := false
	if application {
		// An automation installation can only access the project of its rule.
		if automationExecutionForActor(ctx, actor) != nil {
			return nil, automationAuthorityUnavailable()
		}
		identity, err := liveApplicationIdentityForActor(ctx, tx, actor)
		if err != nil {
			return nil, err
		}
		if err := requireApplicationScope(identity.Scopes, ApplicationScopeWorkItemsRead); err != nil {
			return nil, err
		}
		canWriteScope = slices.Contains(identity.Scopes, ApplicationScopeWorkItemsWrite)
		grants, subjectID = applicationGrants, actor.InstallationID
	}
	result, err := queryRows(ctx, tx, func(row scanner) (crossProjectRecordAccess, error) {
		var projectID, role string
		var revision int64
		if err := row.Scan(&projectID, &revision, &role); err != nil {
			return crossProjectRecordAccess{}, err
		}
		access := newRecordAccess(tx, actor, projectID)
		if !application {
			access.admin, access.projectEditor = role == "admin", role == "editor"
		}
		canEdit := (!application && role != "viewer") || (application && role == "editor" && canWriteScope)
		return crossProjectRecordAccess{access: access, revision: revision, canEdit: canEdit}, nil
	}, selectProjects+grants+` ORDER BY requested.position`, actor.TenantID, subjectID, projectIDs)
	if err != nil {
		return nil, err
	}
	if len(result) != len(projects) {
		return nil, missing("project_not_found", "项目不存在或无法访问")
	}
	return result, nil
}
