package store

import (
	"context"
	"database/sql"
	"fmt"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/viewskit"
)

const (
	viewAccessProject      = "project"
	viewAccessRestricted   = "restricted"
	viewAccessViewer       = "viewer"
	viewAccessCollaborator = "collaborator"
	maxViewAccessGrants    = 200
)

type (
	ViewAccessSettings   = viewskit.ViewAccessSettings
	ViewAccessInput      = viewskit.ViewAccessInput
	ViewAccessGrant      = viewskit.ViewAccessGrant
	ViewAccessGroupGrant = viewskit.ViewAccessGroupGrant
)

const accessibleViewColumns = `project_views.id, project_views.revision, project_views.settings, project_views.access_mode,
	COALESCE(view_grant.role, ''), COALESCE(view_grant.is_direct, false), project_views.active_generation`

func projectViewGrantJoinSQL(memberExpression string) string {
	groupGrant := authzsql.ActivePermissionGroup(authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"), authzsql.Ref(memberExpression), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")))
	return ` LEFT JOIN LATERAL (
		SELECT ` + memberExpression + `::text AS member_id, candidate.role, candidate.is_direct
		FROM (
			SELECT grant_row.role, true AS is_direct FROM project_view_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.project_id,grant_row.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND grant_row.member_id = ` + memberExpression + `
			UNION ALL
			SELECT group_grant.role, false FROM project_view_group_grants group_grant
			WHERE (group_grant.tenant_id,group_grant.project_id,group_grant.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND ` + groupGrant + `
		) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
	) view_grant ON project_views.visibility = 'shared'`
}

func savedViewAccessibleSQL(memberExpression, adminExpression string) string {
	// All callers have a current project member and run this check in the
	// same transaction as their project access and type-visibility checks.
	return fmt.Sprintf(`(project_views.deleted_at IS NULL AND (
		(project_views.visibility = 'private' AND project_views.created_by_member_id = %s)
		OR (project_views.visibility = 'shared' AND (%s::boolean OR project_views.access_mode = 'project' OR view_grant.member_id IS NOT NULL))))`,
		memberExpression, adminExpression)
}

func applyProjectViewCapabilities(view *SavedView, projectRole string) {
	view.CanQuery = projectViewMayQuery(*view, projectRole == "admin")
	admin := projectRole == "admin"
	private := view.Visibility == "private"
	view.CanEdit = private || admin || view.MemberGrantRole == viewAccessCollaborator
	view.CanDelete = private || admin
	view.CanManageAccess = !private && admin
	if private {
		view.AccessMode = ""
	}
}

func allowViewEdit(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, view SavedView, projectRole string) error {
	applyProjectViewCapabilities(&view, projectRole)
	if view.CanEdit {
		if view.Visibility == "private" || projectRole == "admin" || view.MemberGrantDirect {
			return nil
		}
		groups, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT group_id FROM project_view_group_grants WHERE (tenant_id,project_id,view_id)=($1,$2,$3)
			AND role='collaborator'`, actor.TenantID, projectID, view.ID)
		if err != nil {
			return err
		}
		// Lock and recheck live membership so a group revocation cannot race a
		// write that relies solely on the group's collaborator grant.
		allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{projectID: projectID}, groups, true)
		if err != nil || allowed {
			return err
		}
	}
	return &Error{Code: "project_admin_required", Message: "需要项目管理员或视图协作者权限", Status: 403}
}
