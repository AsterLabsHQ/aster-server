package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const panoramaAccessSpace = "space"

// PanoramaViewAccessRevision binds the editable ACL to its administrator and view.
type PanoramaViewAccessRevision string

func ValidPanoramaViewAccessRevision(revision PanoramaViewAccessRevision) bool {
	return ValidPanoramaSettingsRevision(PanoramaSettingsRevision(revision))
}

type PanoramaViewAccessInput struct {
	ViewAccessSettings
	Revision PanoramaViewAccessRevision `json:"revision"`
}

func panoramaViewAccessRevisionFor(actor Principal, view PanoramaView, grants ViewAccessSettings) (PanoramaViewAccessRevision, error) {
	state, err := json.Marshal(struct {
		Tenant, Member, View string
		Grants               ViewAccessSettings
	}{
		Tenant: actor.TenantID, Member: actor.MemberID, View: view.ID, Grants: grants,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(append([]byte("panorama-access:v1\x00"), state...))
	return PanoramaViewAccessRevision(hex.EncodeToString(digest[:])), nil
}

func panoramaViewGrantJoinSQL(memberExpression string) string {
	return fmt.Sprintf(` LEFT JOIN LATERAL (
	SELECT candidate.role, candidate.is_direct
	FROM (
		SELECT grant_row.role, true AS is_direct FROM panorama_view_member_grants grant_row
		WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.member_id) = (v.tenant_id,v.id,%[1]s)
		UNION ALL
		SELECT group_grant.role, false FROM panorama_view_group_grants group_grant
		JOIN tenant_permission_groups g ON (g.tenant_id,g.id) = (group_grant.tenant_id,group_grant.group_id)
		JOIN tenant_permission_group_effective_members roster
			ON (roster.tenant_id,roster.group_id,roster.member_id) = (g.tenant_id,g.id,%[1]s)
		WHERE (group_grant.tenant_id,group_grant.view_id) = (v.tenant_id,v.id)
		AND g.active AND permission_group_space_allows(g.tenant_id,g.space_id,NULL,v.space_id,%[1]s)
	) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
) view_grant ON v.visibility = 'shared'`, memberExpression)
}

func normalizePanoramaViewAccess(settings ViewAccessSettings) (ViewAccessSettings, error) {
	if settings.Mode != panoramaAccessSpace && settings.Mode != viewAccessRestricted {
		return ViewAccessSettings{}, invalidViewAccess("请选择全空间或指定成员可见")
	}
	return normalizeViewAccessGrants(settings)
}

func initialPanoramaViewAccess(input PanoramaViewInput) (ViewAccessSettings, error) {
	if input.Access == nil {
		return ViewAccessSettings{Mode: panoramaAccessSpace}, nil
	}
	if input.Visibility != "shared" {
		return ViewAccessSettings{}, invalidViewAccess("只有共享全景视图可设置访问权限")
	}
	return normalizePanoramaViewAccess(*input.Access)
}

func lockPanoramaGroupCollaborator(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView) error {
	if view.Visibility == "private" || view.CanManageAccess || view.memberGrantDirect {
		return nil
	}
	groups, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT group_id FROM panorama_view_group_grants WHERE (tenant_id,view_id)=($1,$2) AND role='collaborator'`,
		actor.TenantID, view.ID)
	if err != nil {
		return err
	}
	// The home space row fixes effective home eligibility. Lock and reread
	// matching user groups before allowing a write that depends on their grants.
	allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{spaceID: view.SpaceID}, groups, true)
	if err != nil {
		return err
	}
	if !allowed {
		return panoramaViewEditForbidden()
	}
	return nil
}

func panoramaViewEditForbidden() error {
	return &Error{Code: "space_admin_required", Message: "需要空间管理员或全景视图协作者权限", Status: 403}
}

func (s *Store) PanoramaViewAccess(ctx context.Context, actor Principal, viewID string) (PanoramaViewAccessInput, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	defer tx.Rollback()
	view, err := manageablePanoramaView(ctx, tx, actor, viewID, false)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	access, err := readPanoramaViewAccess(ctx, tx, actor, view)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	return access, tx.Commit()
}

func (s *Store) UpdatePanoramaViewAccess(ctx context.Context, actor Principal, viewID string, input PanoramaViewAccessInput) (PanoramaViewAccessInput, error) {
	if actor.IsApplication() {
		return PanoramaViewAccessInput{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) || !ValidPanoramaViewAccessRevision(input.Revision) {
		return PanoramaViewAccessInput{}, invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	settings, err := normalizePanoramaViewAccess(input.ViewAccessSettings)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaViewAccessInput{}, err
	}
	view, err := manageablePanoramaView(ctx, tx, actor, viewID, true)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	current, err := readPanoramaViewAccess(ctx, tx, actor, view)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	if current.Revision != input.Revision {
		return PanoramaViewAccessInput{}, stalePanoramaViewRevision()
	}
	if settings.GroupGrants == nil {
		settings.GroupGrants = current.GroupGrants
	}
	if err := validateViewAccessLimit(settings); err != nil {
		return PanoramaViewAccessInput{}, err
	}
	if current.Mode == settings.Mode && slices.Equal(current.Grants, settings.Grants) && slices.Equal(current.GroupGrants, settings.GroupGrants) {
		return current, tx.Commit()
	}
	if err := replacePanoramaViewGrants(ctx, tx, actor.TenantID, view, current.ViewAccessSettings, settings); err != nil {
		return PanoramaViewAccessInput{}, err
	}
	withdrawNavigation := view.WorkloadNavigationPublished && !panoramaWorkloadNavigationAccessEligible(settings)
	err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET access_mode=$5,revision=revision+1,
		settings=CASE WHEN $6::boolean THEN settings-'workloadNavigationPublished' ELSE settings END
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, view.SpaceID, view.ID, view.rowRevision, settings.Mode, withdrawNavigation).Scan(&view.rowRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaViewAccessInput{}, stalePanoramaViewRevision()
	}
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	if err := s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_updated"); err != nil {
		return PanoramaViewAccessInput{}, err
	}
	view.AccessMode = settings.Mode
	access, err := readPanoramaViewAccess(ctx, tx, actor, view)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	return access, tx.Commit()
}

func manageablePanoramaView(ctx context.Context, tx *sql.Tx, actor Principal, viewID string, write bool) (PanoramaView, error) {
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if view.Visibility != "shared" {
		return PanoramaView{}, invalidViewAccess("只有共享全景视图可设置访问权限")
	}
	if !view.CanManageAccess {
		return PanoramaView{}, &Error{Code: "space_admin_required", Message: "需要空间管理员权限", Status: 403}
	}
	authorization, err := panoramaSpaceScope(tx, actor, view.SpaceID, "panorama_view.manage_access")
	if err != nil {
		return PanoramaView{}, err
	}
	if !write {
		return view, nil
	}
	if _, err := requireSpaceAdmin(ctx, authorization.Transaction(), actor, authorization.SpaceID(), true); err != nil {
		return PanoramaView{}, err
	}
	return findPanoramaView(ctx, tx, actor, viewID)
}

func readPanoramaViewAccess(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView) (PanoramaViewAccessInput, error) {
	settings, err := loadPanoramaViewAccessSettings(ctx, tx, actor.TenantID, view)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	revision, err := panoramaViewAccessRevisionFor(actor, view, settings)
	return PanoramaViewAccessInput{Revision: revision, ViewAccessSettings: settings}, err
}

func loadPanoramaViewAccessSettings(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView) (ViewAccessSettings, error) {
	members, err := queryRows(ctx, tx, func(row scanner) (ViewAccessGrant, error) {
		var grant ViewAccessGrant
		err := row.Scan(&grant.MemberID, &grant.Role)
		return grant, err
	}, `SELECT member_id,role FROM panorama_view_member_grants
		WHERE (tenant_id,view_id)=($1,$2) ORDER BY member_id COLLATE "C"`, tenantID, view.ID)
	if err != nil {
		return ViewAccessSettings{}, err
	}
	groups, err := queryRows(ctx, tx, func(row scanner) (ViewAccessGroupGrant, error) {
		var grant ViewAccessGroupGrant
		err := row.Scan(&grant.GroupID, &grant.Role)
		return grant, err
	}, `SELECT group_id,role FROM panorama_view_group_grants
		WHERE (tenant_id,view_id)=($1,$2) ORDER BY group_id COLLATE "C"`, tenantID, view.ID)
	if err != nil {
		return ViewAccessSettings{}, err
	}
	return ViewAccessSettings{Mode: view.AccessMode, Grants: members, GroupGrants: groups}, nil
}

func replacePanoramaViewGrants(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView, current, settings ViewAccessSettings) error {
	if !slices.Equal(current.Grants, settings.Grants) {
		if err := replacePanoramaMemberGrants(ctx, tx, tenantID, view, current.Grants, settings.Grants); err != nil {
			return err
		}
	}
	if !slices.Equal(current.GroupGrants, settings.GroupGrants) {
		return replacePanoramaGroupGrants(ctx, tx, tenantID, view, current.GroupGrants, settings.GroupGrants)
	}
	return nil
}

func replacePanoramaMemberGrants(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView, previous, grants []ViewAccessGrant) error {
	before := indexBy(previous, func(grant ViewAccessGrant) string { return grant.MemberID })
	ids, roles, changed := make([]string, len(grants)), make([]string, len(grants)), make([]string, 0, len(grants))
	for i, grant := range grants {
		ids[i], roles[i] = grant.MemberID, grant.Role
		if before[grant.MemberID].Role != grant.Role {
			changed = append(changed, grant.MemberID)
		}
	}
	if len(changed) != 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_effective_members
			WHERE (tenant_id,space_id)=($1,$2) AND member_id=ANY($3::text[])`, tenantID, view.SpaceID, changed).Scan(&count); err != nil {
			return err
		}
		if count != len(changed) {
			return invalidViewAccess("新增或修改授权时须选择当前空间的有效成员")
		}
	}
	if len(previous) != 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM panorama_view_member_grants WHERE (tenant_id,view_id)=($1,$2)`, tenantID, view.ID); err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO panorama_view_member_grants (tenant_id,view_id,member_id,role)
		SELECT $1,$2,grant_row.member_id,grant_row.role FROM unnest($3::text[],$4::text[]) AS grant_row(member_id,role)`,
		tenantID, view.ID, ids, roles)
	return err
}

func replacePanoramaGroupGrants(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView, previous, grants []ViewAccessGroupGrant) error {
	ids, roles := make([]string, len(grants)), make([]string, len(grants))
	for i, grant := range grants {
		ids[i], roles[i] = grant.GroupID, grant.Role
	}
	if len(ids) != 0 {
		if err := validatePanoramaViewGroups(ctx, tx, tenantID, view.SpaceID, ids, previous, grants); err != nil {
			return err
		}
	}
	if len(previous) != 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM panorama_view_group_grants WHERE (tenant_id,view_id)=($1,$2)`, tenantID, view.ID); err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO panorama_view_group_grants (tenant_id,view_id,group_id,role)
		SELECT $1,$2,grant_row.group_id,grant_row.role FROM unnest($3::text[],$4::text[]) AS grant_row(group_id,role)`,
		tenantID, view.ID, ids, roles)
	return err
}

func validatePanoramaViewGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, ids []string, previous, grants []ViewAccessGroupGrant) error {
	type groupState struct {
		id     string
		active bool
	}
	groups, err := queryRows(ctx, tx, func(row scanner) (groupState, error) {
		var group groupState
		err := row.Scan(&group.id, &group.active)
		return group, err
	}, `SELECT id,active FROM tenant_permission_groups WHERE tenant_id=$1 AND id=ANY($3::text[])
		AND (space_id IS NULL OR space_id=$2) ORDER BY id COLLATE "C" FOR SHARE`, tenantID, spaceID, ids)
	if err != nil {
		return err
	}
	before := indexBy(previous, func(grant ViewAccessGroupGrant) string { return grant.GroupID })
	desired := indexBy(grants, func(grant ViewAccessGroupGrant) string { return grant.GroupID })
	if len(groups) != len(grants) || slices.ContainsFunc(groups, func(group groupState) bool {
		return !group.active && before[group.id].Role != desired[group.id].Role
	}) {
		return invalidViewAccess("请选择当前租户或所属空间的用户组，新增或修改授权时用户组须已启用")
	}
	return nil
}

func stalePanoramaViewRevision() error {
	return conflict("stale_panorama_view_revision", "全景视图已变更，请刷新后再编辑")
}
