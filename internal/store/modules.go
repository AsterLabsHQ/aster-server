package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const maxProjectModules = 160

func normalizeModules(modules []Module, types map[string]Type) error {
	if len(modules) > maxProjectModules {
		return invalid("invalid_module", "项目最多可设置 160 个模块")
	}
	seen := make(map[string]bool, len(modules))
	for i := range modules {
		if err := normalizeModule(&modules[i], types, seen); err != nil {
			return err
		}
	}
	return nil
}

func normalizeModule(module *Module, types map[string]Type, seen map[string]bool) error {
	module.Name = strings.TrimSpace(module.Name)
	if !configIdentifier.MatchString(module.ID) || seen[module.ID] || !configText(module.Name, 120) || types[module.TypeID].ID == "" {
		return invalid("invalid_module", "模块须填写有效且唯一的标识、名称及当前工作项类型")
	}
	seen[module.ID] = true
	switch module.Icon {
	case "", "layers", "list", "board", "box", "bookmark", "clipboard":
	default:
		return invalid("invalid_module_icon", "请选择可用的模块图标")
	}
	if module.DefaultViewID != "" && !configIdentifier.MatchString(module.DefaultViewID) {
		return invalid("invalid_module_default_view", "默认视图标识无效")
	}
	groups, err := normalizePermissionGroupIDs(module.VisibleGroupIDs)
	if err != nil {
		return invalid("invalid_module_visibility", "模块可见权限组须提供有效且不重复的标识")
	}
	module.VisibleGroupIDs = groups
	return nil
}

func keepModulesForTypes(modules []Module, types []Type) []Module {
	kinds := indexBy(types, func(kind Type) string { return kind.ID })
	result := make([]Module, 0, len(modules))
	for _, module := range modules {
		if _, exists := kinds[module.TypeID]; exists {
			result = append(result, module)
		}
	}
	return result
}

func loadProjectModules(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]Module, error) {
	return queryRows(ctx, tx, func(row scanner) (Module, error) {
		var module Module
		var groups []byte
		if err := row.Scan(&module.ID, &module.TypeID, &module.Name, &module.Icon, &module.Hidden, &module.DefaultViewID, &groups); err != nil {
			return Module{}, err
		}
		if err := json.Unmarshal(groups, &module.VisibleGroupIDs); err != nil {
			return Module{}, err
		}
		if len(module.VisibleGroupIDs) == 0 {
			module.VisibleGroupIDs = nil
		}
		return module, nil
	}, `SELECT id, type_id, name, COALESCE(icon, ''), hidden, COALESCE(default_view_id, ''), to_jsonb(visible_group_ids) FROM module_defs
		WHERE tenant_id = $1 AND project_id = $2 ORDER BY position, id`, tenantID, projectID)
}

func moduleVisibilityGroupIDs(modules []Module) []string {
	var groups []string
	for _, module := range modules {
		groups = append(groups, module.VisibleGroupIDs...)
	}
	slices.Sort(groups)
	return slices.Compact(groups)
}

func validateModuleVisibilityGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, modules []Module) error {
	exists, err := validatePermissionGroupReferences(ctx, tx, tenantID, spaceID, moduleVisibilityGroupIDs(modules))
	if err != nil {
		return err
	}
	if !exists {
		return moduleVisibilityGroupOwnershipError()
	}
	return nil
}

func moduleVisibilityGroupOwnershipError() error {
	return invalid("invalid_module_visibility", "模块可见权限组须为当前租户的全局组或当前空间的自定义组")
}

func visibleProjectModules(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, admin bool) ([]Module, error) {
	modules, err := loadProjectModules(ctx, tx, actor.TenantID, projectID)
	if err != nil || admin {
		return modules, err
	}
	modules, err = filterModuleVisibility(ctx, tx, actor, permissionGroupScope{projectID: projectID}, modules)
	if err != nil {
		return nil, err
	}
	return filterRestrictedModuleDefaults(ctx, tx, actor, projectID, modules)
}

func filterRestrictedModuleDefaults(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, modules []Module) ([]Module, error) {
	ids := moduleDefaultViewIDs(modules)
	if len(ids) == 0 {
		return modules, nil
	}
	unavailable, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT project_views.id FROM project_views`+projectViewGrantJoinSQL("$4")+`
		WHERE (project_views.tenant_id,project_views.project_id)=($1,$2)
		AND project_views.id=ANY($3::text[])
		AND (project_views.deleted_at IS NOT NULL OR (project_views.access_mode='restricted'
		AND NOT (view_grant.member_id IS NOT NULL AND `+savedViewTypeVisibleSQL("$4", "false")+`)))`,
		actor.TenantID, projectID, ids, actor.MemberID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(modules, func(module Module) bool { return slices.Contains(unavailable, module.DefaultViewID) }), nil
}

func filterModuleVisibility(ctx context.Context, tx *sql.Tx, actor Principal, scope permissionGroupScope, modules []Module) ([]Module, error) {
	if !slices.ContainsFunc(modules, func(module Module) bool { return len(module.VisibleGroupIDs) > 0 }) {
		return modules, nil
	}
	memberGroups, err := activePermissionGroupIDs(ctx, tx, actor, scope)
	if err != nil {
		return nil, err
	}
	visible := make([]Module, 0, len(modules))
	for _, module := range modules {
		if len(module.VisibleGroupIDs) == 0 || slices.ContainsFunc(module.VisibleGroupIDs, func(group string) bool {
			return slices.Contains(memberGroups, group)
		}) {
			visible = append(visible, module)
		}
	}
	return visible, nil
}

func (scope configScope) persistModules(ctx context.Context, modules []Module) error {
	if groups := moduleVisibilityGroupIDs(modules); len(groups) > 0 {
		var spaceID string
		if err := scope.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`, scope.args()...).Scan(&spaceID); err != nil {
			return err
		}
		valid, err := validatePermissionGroupReferences(ctx, scope.tx, scope.tenant, spaceID, groups)
		if err != nil {
			return err
		}
		if !valid {
			return moduleVisibilityGroupOwnershipError()
		}
	}
	ids := make([]string, 0, len(modules))
	for position, module := range modules {
		ids = append(ids, module.ID)
		if err := scope.exec(ctx, `INSERT INTO module_defs (tenant_id, project_id, id, type_id, name, position, icon, hidden, default_view_id, visible_group_ids)
			VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, NULLIF($9, ''), COALESCE($10::text[], '{}'::text[]))
			ON CONFLICT (tenant_id, project_id, id) DO UPDATE SET type_id = excluded.type_id, name = excluded.name,
			position = excluded.position, icon = excluded.icon, hidden = excluded.hidden, default_view_id = excluded.default_view_id,
			visible_group_ids = excluded.visible_group_ids`,
			module.ID, module.TypeID, module.Name, position, module.Icon, module.Hidden, module.DefaultViewID, module.VisibleGroupIDs); err != nil {
			return err
		}
	}
	return scope.exec(ctx, `DELETE FROM module_defs WHERE tenant_id = $1 AND project_id = $2 AND NOT (id = ANY($3::text[]))`, ids)
}

func moduleDefaultViewIDs(modules []Module) []string {
	var ids []string
	for _, module := range modules {
		if module.DefaultViewID != "" {
			ids = append(ids, module.DefaultViewID)
		}
	}
	return ids
}

func (scope configScope) checkModuleDefaultViews(ctx context.Context, previous, next ProjectConfig, prior, target *ProjectDefinition) error {
	ids := moduleDefaultViewIDs(next.Modules)
	if len(ids) == 0 {
		return nil
	}
	views, err := queryRows(ctx, scope.tx, scanView, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND deleted_at IS NULL AND id = ANY($3::text[])`,
		scope.args(ids)...)
	if err != nil {
		return err
	}
	byID := indexBy(views, func(view SavedView) string { return view.ID })
	for _, module := range next.Modules {
		if module.DefaultViewID != "" && byID[module.DefaultViewID].TypeID != module.TypeID {
			return invalid("invalid_module_default_view", fmt.Sprintf("模块「%s」的默认视图须为本项目内同类型的共享视图", module.Name))
		}
	}
	nextCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, views,
		indexBy(next.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	oldModules := indexBy(previous.Modules, func(module Module) string { return module.ID })
	var oldCatalog *viewCatalog
	for _, module := range next.Modules {
		if module.DefaultViewID == "" {
			continue
		}
		view := byID[module.DefaultViewID]
		nextErr := nextCatalog.validateSaved(view)
		if nextErr == nil {
			continue
		}
		old := oldModules[module.ID]
		if old.TypeID == module.TypeID && old.DefaultViewID == module.DefaultViewID {
			if isStaleProjectTreeView(nextErr) {
				continue
			}
			// An earlier edit or membership change may already have invalidated this view.
			if oldCatalog == nil {
				catalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, views,
					indexBy(previous.Types, func(kind Type) string { return kind.ID }), prior)
				if err != nil {
					return err
				}
				oldCatalog = &catalog
			}
			if oldCatalog.validateSaved(view) != nil {
				continue
			}
		}
		return invalid("invalid_module_default_view", fmt.Sprintf("模块「%s」的默认视图已失效，请更新或解除绑定", module.Name))
	}
	return nil
}

func (scope configScope) requireViewUnbound(ctx context.Context, viewID string) error {
	return scope.requireNoMatch(ctx, "view_bound_to_module", "此视图用作模块默认视图，请先在项目设置中解除绑定",
		`SELECT EXISTS (SELECT 1 FROM module_defs WHERE tenant_id = $1 AND project_id = $2 AND default_view_id = $3)`, viewID)
}
