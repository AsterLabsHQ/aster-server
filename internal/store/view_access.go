package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"ones.local/backend/internal/authzsql"
)

const (
	viewAccessProject      = "project"
	viewAccessRestricted   = "restricted"
	viewAccessViewer       = "viewer"
	viewAccessCollaborator = "collaborator"
	maxViewAccessGrants    = 200
)

type ViewAccessSettings struct {
	Mode        string                 `json:"mode"`
	Grants      []ViewAccessGrant      `json:"grants"`
	GroupGrants []ViewAccessGroupGrant `json:"groupGrants,omitzero"`
}

type ViewAccessInput struct {
	ViewAccessSettings
	Revision int64 `json:"revision"`
}

type ViewAccessGrant struct {
	MemberID string `json:"memberId"`
	Role     string `json:"role"`
}

type ViewAccessGroupGrant struct {
	GroupID string `json:"groupId"`
	Role    string `json:"role"`
}

func invalidViewAccess(message string) error { return invalid("invalid_view_access", message) }

func normalizeViewAccess(settings ViewAccessSettings) (ViewAccessSettings, error) {
	if settings.Mode != viewAccessProject && settings.Mode != viewAccessRestricted {
		return ViewAccessSettings{}, invalidViewAccess("请选择全项目或指定成员可见")
	}
	return normalizeViewAccessGrants(settings)
}

func normalizeViewAccessGrants(settings ViewAccessSettings) (ViewAccessSettings, error) {
	if err := validateViewAccessLimit(settings); err != nil {
		return ViewAccessSettings{}, err
	}
	settings.Grants = sliceOrEmpty(slices.Clone(settings.Grants))
	slices.SortFunc(settings.Grants, func(a, b ViewAccessGrant) int { return cmp.Compare(a.MemberID, b.MemberID) })
	for i, grant := range settings.Grants {
		if !configIdentifier.MatchString(grant.MemberID) || (i > 0 && grant.MemberID == settings.Grants[i-1].MemberID) ||
			!validViewAccessRole(grant.Role) {
			return ViewAccessSettings{}, invalidViewAccess("请选择不重复的授权成员，并授予查看者或协作者权限")
		}
	}
	settings.GroupGrants = slices.Clone(settings.GroupGrants)
	slices.SortFunc(settings.GroupGrants, func(a, b ViewAccessGroupGrant) int { return cmp.Compare(a.GroupID, b.GroupID) })
	for i, grant := range settings.GroupGrants {
		if !configIdentifier.MatchString(grant.GroupID) || (i > 0 && grant.GroupID == settings.GroupGrants[i-1].GroupID) ||
			!validViewAccessRole(grant.Role) {
			return ViewAccessSettings{}, invalidViewAccess("请选择不重复的授权用户组，并授予查看者或协作者权限")
		}
	}
	return settings, nil
}

func validateViewAccessLimit(settings ViewAccessSettings) error {
	if len(settings.Grants)+len(settings.GroupGrants) > maxViewAccessGrants {
		return invalidViewAccess("单个视图的成员和用户组授权合计最多 200 项")
	}
	return nil
}

func validViewAccessRole(role string) bool {
	return role == viewAccessViewer || role == viewAccessCollaborator
}

func initialViewAccess(input ViewInput) (ViewAccessSettings, error) {
	if input.Access == nil {
		return ViewAccessSettings{Mode: viewAccessProject}, nil
	}
	if input.Visibility != "shared" {
		return ViewAccessSettings{}, invalidViewAccess("只有共享视图可设置成员权限")
	}
	return normalizeViewAccess(*input.Access)
}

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
	view.CanEdit = private || admin || view.memberGrantRole == viewAccessCollaborator
	view.CanDelete = private || admin
	view.CanManageAccess = !private && admin
	if private {
		view.AccessMode = ""
	}
}

func allowViewEdit(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, view SavedView, projectRole string) error {
	applyProjectViewCapabilities(&view, projectRole)
	if view.CanEdit {
		if view.Visibility == "private" || projectRole == "admin" || view.memberGrantDirect {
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

func (s *Store) ProjectViewAccess(ctx context.Context, actor Principal, projectID, viewID string) (ViewAccessInput, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ViewAccessInput{}, err
	}
	defer tx.Rollback()
	view, err := manageableSharedView(ctx, tx, actor, projectID, viewID, false)
	if err != nil {
		return ViewAccessInput{}, err
	}
	access, err := readProjectViewAccess(ctx, tx, actor.TenantID, projectID, view)
	if err != nil {
		return ViewAccessInput{}, err
	}
	return access, tx.Commit()
}

func (s *Store) UpdateProjectViewAccess(ctx context.Context, actor Principal, projectID, viewID string,
	input ViewAccessInput,
) (ViewAccessInput, error) {
	if actor.IsApplication() {
		return ViewAccessInput{}, applicationOperationForbidden()
	}
	if input.Revision < 1 {
		return ViewAccessInput{}, invalid("invalid_view_revision", "请提供视图版本号")
	}
	settings, err := normalizeViewAccess(input.ViewAccessSettings)
	if err != nil {
		return ViewAccessInput{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ViewAccessInput{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return ViewAccessInput{}, err
	}
	view, err := manageableSharedView(ctx, tx, actor, projectID, viewID, true)
	if err != nil {
		return ViewAccessInput{}, err
	}
	if view.Revision != input.Revision {
		return ViewAccessInput{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if err := validateViewAccessMembers(ctx, tx, actor.TenantID, projectID, settings.Grants); err != nil {
		return ViewAccessInput{}, err
	}
	current, err := readProjectViewAccess(ctx, tx, actor.TenantID, projectID, view)
	if err != nil {
		return ViewAccessInput{}, err
	}
	if settings.GroupGrants == nil {
		settings.GroupGrants = current.GroupGrants
	}
	if err := validateViewAccessLimit(settings); err != nil {
		return ViewAccessInput{}, err
	}
	memberGrantsChanged := !slices.Equal(current.Grants, settings.Grants)
	groupGrantsChanged := !slices.Equal(current.GroupGrants, settings.GroupGrants)
	if current.Mode == settings.Mode && !memberGrantsChanged && !groupGrantsChanged {
		return current, tx.Commit()
	}
	if groupGrantsChanged {
		if err := validateViewAccessGroups(ctx, tx, actor.TenantID, projectID, current.GroupGrants, settings.GroupGrants); err != nil {
			return ViewAccessInput{}, err
		}
	}
	args := []any{actor.TenantID, projectID, viewID}
	if memberGrantsChanged {
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_view_member_grants WHERE (tenant_id,project_id,view_id) = ($1,$2,$3)`, args...); err != nil {
			return ViewAccessInput{}, err
		}
		if err := insertViewAccessGrants(ctx, tx, actor.TenantID, projectID, viewID, settings.Grants); err != nil {
			return ViewAccessInput{}, err
		}
	}
	if groupGrantsChanged {
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_view_group_grants WHERE (tenant_id,project_id,view_id) = ($1,$2,$3)`, args...); err != nil {
			return ViewAccessInput{}, err
		}
		if err := insertViewAccessGroupGrants(ctx, tx, actor.TenantID, projectID, viewID, settings.GroupGrants); err != nil {
			return ViewAccessInput{}, err
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE project_views SET access_mode=$5, revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) RETURNING revision`, append(args, view.Revision, settings.Mode)...).Scan(&view.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ViewAccessInput{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if err != nil {
		return ViewAccessInput{}, err
	}
	if err := appendSharedViewEvent(ctx, tx, actor, projectID, view, "project.view_updated"); err != nil {
		return ViewAccessInput{}, err
	}
	view.AccessMode = settings.Mode
	result, err := readProjectViewAccess(ctx, tx, actor.TenantID, projectID, view)
	if err != nil {
		return ViewAccessInput{}, err
	}
	return result, tx.Commit()
}

func manageableSharedView(ctx context.Context, tx *sql.Tx, actor Principal, projectID, viewID string, write bool) (SavedView, error) {
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.manage_access", write)
	if err != nil {
		return SavedView{}, err
	}
	if err := allowViewWrite("shared", role); err != nil {
		return SavedView{}, err
	}
	view, err := findView(ctx, tx, actor, projectID, viewID, true)
	if errors.Is(err, sql.ErrNoRows) {
		return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
	}
	if err != nil {
		return SavedView{}, err
	}
	if view.Visibility != "shared" {
		return SavedView{}, invalidViewAccess("只有共享视图可设置成员权限")
	}
	return view, nil
}

func readProjectViewAccess(ctx context.Context, tx *sql.Tx, tenantID, projectID string, view SavedView) (ViewAccessInput, error) {
	grants, err := queryRows(ctx, tx, func(row scanner) (ViewAccessGrant, error) {
		var item ViewAccessGrant
		err := row.Scan(&item.MemberID, &item.Role)
		return item, err
	}, `SELECT member_id, role FROM project_view_member_grants
		WHERE (tenant_id,project_id,view_id) = ($1,$2,$3) ORDER BY member_id COLLATE "C"`, tenantID, projectID, view.ID)
	if err != nil {
		return ViewAccessInput{}, err
	}
	groupGrants, err := queryRows(ctx, tx, func(row scanner) (ViewAccessGroupGrant, error) {
		var item ViewAccessGroupGrant
		err := row.Scan(&item.GroupID, &item.Role)
		return item, err
	}, `SELECT group_id, role FROM project_view_group_grants
		WHERE (tenant_id,project_id,view_id) = ($1,$2,$3) ORDER BY group_id COLLATE "C"`, tenantID, projectID, view.ID)
	if err != nil {
		return ViewAccessInput{}, err
	}
	return ViewAccessInput{ViewAccessSettings: ViewAccessSettings{Mode: view.AccessMode, Grants: grants, GroupGrants: groupGrants}, Revision: view.Revision}, nil
}

func validateViewAccessMembers(ctx context.Context, tx *sql.Tx, tenantID, projectID string, grants []ViewAccessGrant) error {
	if len(grants) == 0 {
		return nil
	}
	ids := make([]string, len(grants))
	for i, grant := range grants {
		ids[i] = grant.MemberID
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members membership JOIN tenant_members member
		ON (member.tenant_id,member.id) = (membership.tenant_id,membership.member_id)
		WHERE (membership.tenant_id,membership.project_id)=($1,$2) AND membership.member_id=ANY($3::text[])
		AND member.disabled_at IS NULL`, tenantID, projectID, ids).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(grants) {
		return invalidViewAccess("授权成员须是当前项目的有效成员")
	}
	return nil
}

func insertViewAccessGrants(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID string, grants []ViewAccessGrant) error {
	if len(grants) == 0 {
		return nil
	}
	ids, roles := make([]string, len(grants)), make([]string, len(grants))
	for i, grant := range grants {
		ids[i], roles[i] = grant.MemberID, grant.Role
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO project_view_member_grants (tenant_id,project_id,view_id,member_id,role)
		SELECT $1,$2,$3,grant_row.member_id,grant_row.role FROM unnest($4::text[],$5::text[]) AS grant_row(member_id,role)`,
		tenantID, projectID, viewID, ids, roles)
	return err
}

func validateViewAccessGroups(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, grants []ViewAccessGroupGrant) error {
	if len(grants) == 0 {
		return nil
	}
	ids := make([]string, len(grants))
	for i, grant := range grants {
		ids[i] = grant.GroupID
	}
	type groupState struct {
		id     string
		active bool
	}
	groups, err := queryRows(ctx, tx, func(row scanner) (groupState, error) {
		var group groupState
		err := row.Scan(&group.id, &group.active)
		return group, err
	}, `SELECT permission_group.id, permission_group.active FROM tenant_permission_groups permission_group
		JOIN projects project ON (project.tenant_id,project.id)=(permission_group.tenant_id,$2)
		WHERE permission_group.tenant_id=$1 AND permission_group.id=ANY($3::text[])
		AND (permission_group.space_id IS NULL OR permission_group.space_id=project.space_id)
		ORDER BY permission_group.id COLLATE "C" FOR SHARE OF permission_group`, tenantID, projectID, ids)
	if err != nil {
		return err
	}
	before := indexBy(previous, func(grant ViewAccessGroupGrant) string { return grant.GroupID })
	desired := indexBy(grants, func(grant ViewAccessGroupGrant) string { return grant.GroupID })
	if len(groups) != len(grants) || slices.ContainsFunc(groups, func(group groupState) bool {
		return !group.active && before[group.id].Role != desired[group.id].Role
	}) {
		return invalidViewAccess("请选择当前租户或项目所属空间的用户组，新增或修改授权时用户组须已启用")
	}
	return nil
}

func insertViewAccessGroupGrants(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID string, grants []ViewAccessGroupGrant) error {
	if len(grants) == 0 {
		return nil
	}
	ids, roles := make([]string, len(grants)), make([]string, len(grants))
	for i, grant := range grants {
		ids[i], roles[i] = grant.GroupID, grant.Role
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO project_view_group_grants (tenant_id,project_id,view_id,group_id,role)
		SELECT $1,$2,$3,grant_row.group_id,grant_row.role FROM unnest($4::text[],$5::text[]) AS grant_row(group_id,role)`,
		tenantID, projectID, viewID, ids, roles)
	return err
}
