package views

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type storedProjectViewSettings struct {
	ViewInput
	TreeBinding string `json:"treeBinding,omitempty"`
}

const accessibleViewColumnsSQL = `project_views.id, project_views.revision, project_views.settings, project_views.access_mode,
	COALESCE(view_grant.role, ''), COALESCE(view_grant.is_direct, false), project_views.active_generation`

const projectViewRecycleBinColumnsSQL = `project_views.id,project_views.settings->>'name',project_views.visibility,
	project_views.revision,project_views.deleted_at,COALESCE(project_views.deleted_by_member_id,'')`

const projectViewRecycleBinAccessibleSQL = `project_views.deleted_at IS NOT NULL
	AND ((project_views.visibility='private' AND project_views.created_by_member_id=$3)
		OR (project_views.visibility='shared' AND $4::boolean))`

func (s *Service) CreateView(ctx context.Context, actor Actor, projectID string, input ViewInput) (SavedView, error) {
	if actor.IsApplication() {
		return SavedView{}, applicationOperationForbidden()
	}
	if input.Revision != 0 {
		return SavedView{}, invalid("invalid_view_revision", "新建视图时省略版本号")
	}
	if err := s.collaborators.ProjectViews.NormalizeView(&input); err != nil {
		return SavedView{}, err
	}
	seed, err := fixedViewSeed(input)
	if err != nil {
		return SavedView{}, err
	}
	access, err := initialViewAccess(input)
	if err != nil {
		return SavedView{}, err
	}
	input.RecordIDs, input.Access = nil, nil
	return writeValue(ctx, s, func(tx *sql.Tx) (SavedView, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID()); err != nil {
			return SavedView{}, err
		}
		role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.create", true)
		if err != nil {
			return SavedView{}, err
		}
		if err := allowViewWrite(input.Visibility, role); err != nil {
			return SavedView{}, err
		}
		if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, input.TypeID, role); err != nil {
			return SavedView{}, err
		}
		view := SavedView{ViewInput: input, ID: uuid.NewString(), AccessMode: access.Mode, ActiveGeneration: 1}
		data, err := s.collaborators.ProjectViews.PrepareCreate(ctx, tx, actor, projectID, role, input, &view)
		if err != nil {
			return SavedView{}, err
		}
		if len(seed) != 0 {
			if err := s.collaborators.ProjectViews.CheckFixedViewRecords(ctx, tx, actor, projectID, input.TypeID, role, seed, true); err != nil {
				return SavedView{}, err
			}
		}
		if err := validateViewAccessMembers(ctx, tx, actor.TenantID(), projectID, access.Grants); err != nil {
			return SavedView{}, err
		}
		if err := validateViewAccessGroups(ctx, tx, actor.TenantID(), projectID, nil, access.GroupGrants); err != nil {
			return SavedView{}, err
		}
		view.Revision = 1
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_views (tenant_id, project_id, id, created_by_member_id, visibility, revision, settings, access_mode)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			actor.TenantID(), projectID, view.ID, actor.MemberID(), view.Visibility, view.Revision, data, access.Mode); err != nil {
			return SavedView{}, err
		}
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), projectID, "view", view.ID, view.Name); err != nil {
			return SavedView{}, err
		}
		if err := insertViewAccessGrants(ctx, tx, actor.TenantID(), projectID, view.ID, access.Grants); err != nil {
			return SavedView{}, err
		}
		if err := insertViewAccessGroupGrants(ctx, tx, actor.TenantID(), projectID, view.ID, access.GroupGrants); err != nil {
			return SavedView{}, err
		}
		if len(seed) != 0 {
			if _, err := addFixedViewRecords(ctx, tx, actor.TenantID(), projectID, view.ID, seed); err != nil {
				return SavedView{}, err
			}
		}
		if err := s.appendSharedViewEvent(ctx, tx, actor, projectID, view, "project.view_created"); err != nil {
			return SavedView{}, err
		}
		if err := s.collaborators.ProjectViews.ProjectCommandMetadata(ctx, tx, actor, projectID, role, &view); err != nil {
			return SavedView{}, err
		}
		return view, nil
	})
}

func (s *Service) UpdateView(ctx context.Context, actor Actor, projectID, viewID string, edit ProjectViewEditInput) (SavedView, error) {
	if !ValidProjectViewSettingsRevision(edit.Revision) {
		return SavedView{}, invalid("invalid_view_revision", "请提供当前可编辑视图设置的版本")
	}
	input := edit.ViewInput
	input.Revision = 0
	if input.RecordIDs != nil {
		return SavedView{}, invalidFixedViewMembership()
	}
	if input.Access != nil {
		return SavedView{}, invalidViewAccess("请通过视图权限接口修改授权")
	}
	scopeSpecified := input.Scope != ""
	requestedAudience := input.CriteriaAudience
	// Normalization collapses an explicit empty board into nil.
	edit.BoardSpecified = input.Board != nil
	if err := s.collaborators.ProjectViews.NormalizeView(&input); err != nil {
		return SavedView{}, err
	}
	edit.ViewInput = input
	return writeValue(ctx, s, func(tx *sql.Tx) (SavedView, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID()); err != nil {
			return SavedView{}, err
		}
		role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.edit", true)
		if err != nil {
			return SavedView{}, err
		}
		item, err := s.findView(ctx, tx, actor, projectID, viewID, role == "admin")
		if errors.Is(err, sql.ErrNoRows) {
			return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
		}
		if err != nil {
			return SavedView{}, err
		}
		if err := allowViewEdit(ctx, tx, actor, projectID, item, role); err != nil {
			return SavedView{}, err
		}
		if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, item.TypeID, role); err != nil {
			return SavedView{}, err
		}
		if item.Visibility != input.Visibility {
			return SavedView{}, invalid("immutable_view_visibility", "可见范围不可修改，可另存为新视图")
		}
		if scopeSpecified && item.Scope != input.Scope {
			return SavedView{}, conflict("immutable_view_scope", "不能修改已保存视图的范围方式，请另存为新视图")
		}
		input.Scope = item.Scope
		if input.Scope == viewScopeFixed && item.TypeID != input.TypeID {
			return SavedView{}, conflict("immutable_fixed_view_type", "不能修改固定范围视图的工作项类型")
		}
		if requestedAudience == "" {
			input.CriteriaAudience = item.CriteriaAudience
		}
		audienceChanged := item.CriteriaAudience != input.CriteriaAudience
		if audienceChanged && (role != "admin" || !edit.ReplaceCriteria) {
			return SavedView{}, projectViewCriteriaForbidden()
		}
		fullCriteria := role == "admin" || (item.Visibility == "private" && edit.ReplaceCriteria)
		if edit.ReplaceCriteria && !fullCriteria {
			return SavedView{}, projectViewCriteriaForbidden()
		}
		if !fullCriteria && (item.TypeID != input.TypeID || item.Mode != input.Mode) {
			return SavedView{}, projectViewCriteriaForbidden()
		}
		if item.TypeID != input.TypeID {
			if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, input.TypeID, role); err != nil {
				return SavedView{}, err
			}
		}
		edit.ViewInput = input
		plan, err := s.collaborators.ProjectViews.PrepareUpdate(ctx, tx, actor, projectID, role, item, edit)
		if err != nil {
			return SavedView{}, err
		}
		if plan.Unchanged {
			return plan.Visible, nil
		}
		candidate := plan.Candidate
		candidate.Revision++
		if err := (viewsWriter{}).UpdateSharedProjectView(ctx, tx, actor.TenantID(), projectID, viewID, plan.SettingsJSON, candidate.Revision); err != nil {
			return SavedView{}, err
		}
		if item.Name != candidate.Name {
			if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), projectID, "view", viewID, candidate.Name); err != nil {
				return SavedView{}, err
			}
		}
		if err := s.appendSharedViewEvent(ctx, tx, actor, projectID, candidate, "project.view_updated"); err != nil {
			return SavedView{}, err
		}
		if err := s.collaborators.ProjectViews.ProjectCommandMetadata(ctx, tx, actor, projectID, role, &candidate); err != nil {
			return SavedView{}, err
		}
		return candidate, nil
	})
}

func (s *Service) UpdateFixedViewMembership(ctx context.Context, actor Actor, projectID, viewID string, input FixedViewMembershipInput) (SavedView, error) {
	input, err := normalizeFixedViewMembership(input)
	if err != nil {
		return SavedView{}, err
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (SavedView, error) {
		var role string
		if len(input.AddRecordIDs) != 0 {
			if err := s.collaborators.ProjectViews.AuthorizeCompleteWrite(ctx, tx, actor, projectID); err != nil {
				return SavedView{}, err
			}
			role = "admin"
		} else {
			if err := lockTenantDirectory(ctx, tx, actor.TenantID()); err != nil {
				return SavedView{}, err
			}
			var err error
			role, err = projectViewRole(ctx, tx, actor, projectID, "project_view.edit_membership", true)
			if err != nil {
				return SavedView{}, err
			}
		}
		view, err := s.findView(ctx, tx, actor, projectID, viewID, role == "admin")
		if errors.Is(err, sql.ErrNoRows) {
			return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
		}
		if err != nil {
			return SavedView{}, err
		}
		if err := allowViewEdit(ctx, tx, actor, projectID, view, role); err != nil {
			return SavedView{}, err
		}
		if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, view.TypeID, role); err != nil {
			return SavedView{}, err
		}
		if view.Scope != viewScopeFixed {
			return SavedView{}, conflict("view_not_fixed", "仅固定范围视图可以增删指定工作项")
		}
		if err := s.collaborators.ProjectViews.CheckFixedViewRecords(ctx, tx, actor, projectID, view.TypeID, role, input.AddRecordIDs, true); err != nil {
			return SavedView{}, err
		}
		if err := s.collaborators.ProjectViews.CheckFixedViewRecords(ctx, tx, actor, projectID, view.TypeID, role, input.RemoveRecordIDs, false); err != nil {
			return SavedView{}, err
		}
		if err := s.collaborators.ProjectViews.CheckMembershipRevision(ctx, tx, actor, projectID, role, view, input.Revision); err != nil {
			return SavedView{}, err
		}
		if err := s.applyFixedViewMembership(ctx, tx, actor, projectID, &view, input); err != nil {
			return SavedView{}, err
		}
		if err := s.collaborators.ProjectViews.ProjectCommandMetadata(ctx, tx, actor, projectID, role, &view); err != nil {
			return SavedView{}, err
		}
		return view, nil
	})
}

func (s *Service) DeleteView(ctx context.Context, actor Actor, projectID, viewID string, revision ProjectViewLifecycleRevision) error {
	if !ValidProjectViewLifecycleRevision(revision) {
		return invalid("invalid_view_revision", "请提供视图版本号")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.delete", true)
		if err != nil {
			return err
		}
		item, err := s.findView(ctx, tx, actor, projectID, viewID, role == "admin")
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := allowViewWrite(item.Visibility, role); err != nil {
			return err
		}
		if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, item.TypeID, role); err != nil {
			return err
		}
		if projectViewLifecycleRevision(actor, projectID, item.ID, false, item.Revision) != revision {
			return conflict("stale_view_revision", "视图已更改，请刷新后重试")
		}
		if err := requireViewUnbound(ctx, tx, actor.TenantID(), projectID, viewID); err != nil {
			return err
		}
		nextRevision, err := viewsWriter{}.MarkProjectViewDeleted(ctx, tx, actor.TenantID(), projectID, item.ID, actor.MemberID(), item.Revision)
		if err != nil {
			return err
		}
		item.Revision = nextRevision
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), projectID, "view", item.ID, ""); err != nil {
			return err
		}
		return s.appendSharedViewEvent(ctx, tx, actor, projectID, item, "project.view_deleted")
	})
}

func (s *Service) ViewRecycleBin(ctx context.Context, actor Actor, projectID string, input RecordPageQuery) (ViewRecycleBinPage, error) {
	if actor.IsApplication() {
		return ViewRecycleBinPage{}, applicationOperationForbidden()
	}
	limit, position, err := recycleBinPagination(input, actor, "project_view", projectID)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	return readValue(ctx, s, func(tx *sql.Tx) (ViewRecycleBinPage, error) {
		role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.read_deleted", false)
		if err != nil {
			return ViewRecycleBinPage{}, err
		}
		typeVisible := `($4::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
			SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
				(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
			AND (cardinality(kind.read_group_ids) = 0 OR ` +
			authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(3), authzsql.GroupIDsColumn(authzsql.Table("kind"))) + `)))`
		rows, err := tx.QueryContext(ctx, `SELECT `+projectViewRecycleBinColumnsSQL+` FROM project_views
			WHERE (tenant_id,project_id)=($1,$2) AND `+projectViewRecycleBinAccessibleSQL+` AND `+typeVisible+`
			AND ($5::timestamptz IS NULL OR (deleted_at,id)<($5,$6)) ORDER BY deleted_at DESC,id DESC LIMIT $7`,
			actor.TenantID(), projectID, actor.MemberID(), role == "admin", position.DeletedAt, position.ID, limit+1)
		items, err := scanRows(rows, err, scanViewRecycleBinEntry)
		if err != nil {
			return ViewRecycleBinPage{}, err
		}
		for i := range items {
			item := &items[i]
			item.Revision = projectViewLifecycleRevision(actor, projectID, item.ID, true, item.RowRevision)
		}
		return paginateViewRecycleBin(items, limit, position.Scope)
	})
}

func (s *Service) RestoreViewFromRecycleBin(ctx context.Context, actor Actor, projectID, viewID string, revision ProjectViewLifecycleRevision) (ViewRecycleBinEntry, error) {
	if actor.IsApplication() {
		return ViewRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !ValidProjectViewLifecycleRevision(revision) || !configIdentifier.MatchString(viewID) {
		return ViewRecycleBinEntry{}, invalid("invalid_view_revision", "请选择有效的视图和当前修订号")
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (ViewRecycleBinEntry, error) {
		role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.restore", true)
		if err != nil {
			return ViewRecycleBinEntry{}, err
		}
		typeVisible := `($4::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
			SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
				(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
			AND (cardinality(kind.read_group_ids) = 0 OR ` +
			authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(3), authzsql.GroupIDsColumn(authzsql.Table("kind"))) + `)))`
		entry, err := scanViewRecycleBinEntry(tx.QueryRowContext(ctx, `SELECT `+projectViewRecycleBinColumnsSQL+` FROM project_views
			WHERE (tenant_id,project_id,id)=($1,$2,$5) AND `+projectViewRecycleBinAccessibleSQL+` AND `+typeVisible,
			actor.TenantID(), projectID, actor.MemberID(), role == "admin", viewID))
		if errors.Is(err, sql.ErrNoRows) {
			return ViewRecycleBinEntry{}, missing("view_not_found", "回收站中的视图不存在或无法访问")
		}
		if err != nil {
			return ViewRecycleBinEntry{}, err
		}
		if role != "admin" {
			var typeID string
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(settings->>'typeId','') FROM project_views
				WHERE (tenant_id,project_id,id)=($1,$2,$3)`, actor.TenantID(), projectID, viewID).Scan(&typeID); err != nil {
				return ViewRecycleBinEntry{}, err
			}
			if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, typeID, role); err != nil {
				var denied *Error
				if errors.As(err, &denied) && denied.Code == "unknown_view_type" {
					return ViewRecycleBinEntry{}, missing("view_not_found", "回收站中的视图不存在或无法访问")
				}
				return ViewRecycleBinEntry{}, err
			}
		}
		if projectViewLifecycleRevision(actor, projectID, entry.ID, true, entry.RowRevision) != revision {
			return ViewRecycleBinEntry{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
		}
		if entry.Visibility == "shared" {
			view, err := s.scanProjectView(tx.QueryRowContext(ctx, `SELECT id,revision,settings FROM project_views
				WHERE (tenant_id,project_id,id)=($1,$2,$3) AND deleted_at IS NOT NULL`, actor.TenantID(), projectID, viewID), false, false)
			if err != nil {
				return ViewRecycleBinEntry{}, err
			}
			if err := s.collaborators.ProjectViews.ValidateSharedRestore(ctx, tx, actor, projectID, view); err != nil {
				return ViewRecycleBinEntry{}, err
			}
		}
		err = tx.QueryRowContext(ctx, `UPDATE project_views SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1,active_generation=active_generation+1,
			search_metadata_changed_at=`+searchMetadataChangeClockSQL+`
			WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
			actor.TenantID(), projectID, viewID, entry.RowRevision).Scan(&entry.RowRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return ViewRecycleBinEntry{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
		}
		if err != nil {
			return ViewRecycleBinEntry{}, err
		}
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), projectID, "view", entry.ID, entry.Name); err != nil {
			return ViewRecycleBinEntry{}, err
		}
		entry.Revision = projectViewLifecycleRevision(actor, projectID, entry.ID, false, entry.RowRevision)
		view := SavedView{ID: entry.ID, ViewInput: ViewInput{Visibility: entry.Visibility, Revision: entry.RowRevision}}
		if err := s.appendSharedViewEvent(ctx, tx, actor, projectID, view, "project.view_restored"); err != nil {
			return ViewRecycleBinEntry{}, err
		}
		return entry, nil
	})
}

func projectViewRole(ctx context.Context, tx *sql.Tx, actor Actor, projectID, permissionID string, lock bool) (string, error) {
	scope, err := projectAuthContext(tx, actor, projectID, permissionID)
	if err != nil {
		return "", err
	}
	_, _, role, err := projectRoleAccess(ctx, scope.Transaction(), actor, scope.ProjectID(), lock)
	return role, err
}

func (s *Service) findView(ctx context.Context, tx *sql.Tx, actor Actor, projectID, viewID string, admin bool) (SavedView, error) {
	grantJoin := ` LEFT JOIN LATERAL (
		SELECT $4::text AS member_id, candidate.role, candidate.is_direct
		FROM (
			SELECT grant_row.role, true AS is_direct FROM project_view_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.project_id,grant_row.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND grant_row.member_id = $4
			UNION ALL
			SELECT group_grant.role, false FROM project_view_group_grants group_grant
			WHERE (group_grant.tenant_id,group_grant.project_id,group_grant.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND ` +
		authzsql.ActivePermissionGroup(authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"), authzsql.Param(4), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id"))) + `
		) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
	) view_grant ON project_views.visibility = 'shared'`
	accessible := `(project_views.deleted_at IS NULL AND (
		(project_views.visibility = 'private' AND project_views.created_by_member_id = $4)
		OR (project_views.visibility = 'shared' AND ($5::boolean OR project_views.access_mode = 'project' OR view_grant.member_id IS NOT NULL))))`
	typeVisible := `($5::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
		SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
			(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
		AND (cardinality(kind.read_group_ids) = 0 OR ` +
		authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(4), authzsql.GroupIDsColumn(authzsql.Table("kind"))) + `)))`
	return s.scanProjectView(tx.QueryRowContext(ctx, `SELECT `+accessibleViewColumnsSQL+` FROM project_views`+grantJoin+`
		WHERE (project_views.tenant_id,project_views.project_id,project_views.id) = ($1,$2,$3)
		AND `+accessible+` AND `+typeVisible, actor.TenantID(), projectID, viewID, actor.MemberID(), admin), true, true)
}

func (s *Service) scanProjectView(row scanner, withMode, withGrant bool) (SavedView, error) {
	var item SavedView
	var revision int64
	var data []byte
	targets := []any{&item.ID, &revision, &data}
	if withMode {
		targets = append(targets, &item.AccessMode)
	}
	if withGrant {
		targets = append(targets, &item.MemberGrantRole, &item.MemberGrantDirect, &item.ActiveGeneration)
	}
	if err := row.Scan(targets...); err != nil {
		return SavedView{}, err
	}
	var settings storedProjectViewSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return SavedView{}, err
	}
	item.ViewInput, item.TreeBinding = settings.ViewInput, settings.TreeBinding
	item.RecordIDs, item.Access = nil, nil
	if s.collaborators.ProjectViews.NormalizeStoredView != nil {
		s.collaborators.ProjectViews.NormalizeStoredView(&item)
	}
	item.Revision = revision
	return item, nil
}

func requireViewTypeWriteAccess(ctx context.Context, tx *sql.Tx, actor Actor, projectID, typeID, role string) error {
	if role == "admin" || typeID == "" {
		return nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT to_jsonb(read_group_ids) FROM entity_types
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, actor.TenantID(), projectID, typeID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var groups []string
	if err := json.Unmarshal(raw, &groups); err != nil {
		return err
	}
	if len(groups) == 0 {
		return nil
	}
	allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{projectID: projectID}, groups, true)
	if err == nil && !allowed {
		return invalid("unknown_view_type", "请选择当前项目的工作项类型")
	}
	return err
}

func requireViewUnbound(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID string) error {
	var bound bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM module_defs WHERE tenant_id = $1 AND project_id = $2 AND default_view_id = $3)`,
		tenantID, projectID, viewID).Scan(&bound); err != nil {
		return err
	}
	if bound {
		return conflict("view_bound_to_module", "此视图用作模块默认视图，请先在项目设置中解除绑定")
	}
	return nil
}

func allowViewWrite(visibility, role string) error {
	if visibility == "shared" && role != "admin" {
		return forbidden("project_admin_required", "需要项目管理员权限管理共享视图")
	}
	return nil
}

func projectViewCriteriaForbidden() error {
	return forbidden("project_view_criteria_forbidden", "当前成员不能替换此视图的部分设置")
}

func invalidFixedViewMembership() error {
	return invalid("invalid_fixed_view_membership", "请提交有效、可访问且属于视图类型的工作项，单次最多 500 项且增删不能重复")
}

func fixedViewSeed(input ViewInput) ([]string, error) {
	if input.RecordIDs == nil {
		return nil, nil
	}
	if input.Scope != viewScopeFixed || !validRecordIDs(*input.RecordIDs, maxFixedViewMembershipEdit) {
		return nil, invalidFixedViewMembership()
	}
	return slices.Sorted(slices.Values(*input.RecordIDs)), nil
}

func normalizeFixedViewMembership(input FixedViewMembershipInput) (FixedViewMembershipInput, error) {
	if !ValidProjectViewMembershipRevision(input.Revision) {
		return FixedViewMembershipInput{}, invalid("invalid_view_revision", "请提供视图版本号")
	}
	total := len(input.AddRecordIDs) + len(input.RemoveRecordIDs)
	if total == 0 || total > maxFixedViewMembershipEdit || !validRecordIDs(input.AddRecordIDs, maxFixedViewMembershipEdit) ||
		!validRecordIDs(input.RemoveRecordIDs, maxFixedViewMembershipEdit) {
		return FixedViewMembershipInput{}, invalidFixedViewMembership()
	}
	input.AddRecordIDs = slices.Sorted(slices.Values(input.AddRecordIDs))
	input.RemoveRecordIDs = slices.Sorted(slices.Values(input.RemoveRecordIDs))
	for _, id := range input.RemoveRecordIDs {
		if _, overlaps := slices.BinarySearch(input.AddRecordIDs, id); overlaps {
			return FixedViewMembershipInput{}, invalidFixedViewMembership()
		}
	}
	return input, nil
}

func addFixedViewRecords(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID string, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO project_view_records (tenant_id,project_id,view_id,record_id)
		SELECT $1,$2,$3,selection.id FROM unnest($4::uuid[]) AS selection(id) ON CONFLICT DO NOTHING`, tenantID, projectID, viewID, ids)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *Service) applyFixedViewMembership(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, view *SavedView, input FixedViewMembershipInput) error {
	var removed int64
	if len(input.RemoveRecordIDs) != 0 {
		result, err := tx.ExecContext(ctx, `DELETE FROM project_view_records
			WHERE (tenant_id,project_id,view_id)=($1,$2,$3) AND record_id=ANY($4::uuid[])`,
			actor.TenantID(), projectID, view.ID, input.RemoveRecordIDs)
		if err != nil {
			return err
		}
		removed, err = result.RowsAffected()
		if err != nil {
			return err
		}
	}
	added, err := addFixedViewRecords(ctx, tx, actor.TenantID(), projectID, view.ID, input.AddRecordIDs)
	if err != nil {
		return err
	}
	if added+removed == 0 {
		return nil
	}
	if added > 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_view_records WHERE (tenant_id,project_id,view_id)=($1,$2,$3)`,
			actor.TenantID(), projectID, view.ID).Scan(&count); err != nil {
			return err
		}
		if count > maxFixedViewMembership {
			return conflict("fixed_view_membership_limit", "固定范围视图最多包含 5000 项工作项")
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE project_views SET revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) RETURNING revision`,
		actor.TenantID(), projectID, view.ID, view.Revision).Scan(&view.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if err != nil {
		return err
	}
	return s.appendSharedViewEvent(ctx, tx, actor, projectID, *view, "project.view_updated")
}

func (s *Service) appendSharedViewEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, view SavedView, eventType string) error {
	if view.Visibility == "private" {
		return nil
	}
	return s.appendProjectEvent(ctx, tx, actor, projectID, eventType, "project_view", view.ID, view.Revision,
		map[string]string{"viewId": view.ID})
}

func projectViewLifecycleRevision(actor Actor, projectID, viewID string, deleted bool, rowRevision int64) ProjectViewLifecycleRevision {
	scope := strings.Join([]string{"project-view-lifecycle:v1", actor.TenantID(), projectID, actor.MemberID(), viewID,
		strconv.FormatBool(deleted), strconv.FormatInt(rowRevision, 10)}, "\x00")
	sum := sha256.Sum256([]byte(scope))
	return ProjectViewLifecycleRevision(hex.EncodeToString(sum[:]))
}

func scanViewRecycleBinEntry(row scanner) (ViewRecycleBinEntry, error) {
	var entry ViewRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.Visibility, &entry.RowRevision, &entry.DeletedAt, &entry.DeletedByMemberID)
	entry.DeletedAt = entry.DeletedAt.UTC()
	return entry, err
}

func paginateViewRecycleBin(items []ViewRecycleBinEntry, limit int, scope string) (ViewRecycleBinPage, error) {
	page := ViewRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) <= limit {
		return page, nil
	}
	page.Items = items[:limit]
	last := page.Items[limit-1]
	var err error
	page.NextCursor, err = recycleBinCursor(scope, last.ID, last.DeletedAt)
	return page, err
}
