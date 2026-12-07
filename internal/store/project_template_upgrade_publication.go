package store

import (
	"context"
)

func readTemplateUpgradeProjectViews(ctx context.Context, scope configScope) ([]SavedView, error) {
	return queryRows(ctx, scope.tx, func(row scanner) (SavedView, error) {
		return scanProjectView(row, true, false)
	}, `SELECT id, revision, settings, access_mode FROM project_views
		WHERE (tenant_id,project_id)=($1,$2) AND visibility='shared' AND deleted_at IS NULL ORDER BY id`, scope.args()...)
}

func (scope configScope) checkTemplateUpgradeViews(ctx context.Context, previousConfig, nextConfig ProjectConfig,
	prior, target *ProjectDefinition, previous []SavedView, nextViews []templateViewSnapshot) error {
	previousByID := indexBy(previous, func(view SavedView) string { return view.ID })
	next := make([]SavedView, 0, len(nextViews))
	byID := make(map[string]SavedView, len(nextViews))
	for _, view := range nextViews {
		item := SavedView{ID: view.SourceID, ViewInput: view.ViewInput}
		if item.ID == "" || byID[item.ID].ID != "" || item.Visibility != "shared" || item.Access != nil || item.RecordIDs != nil {
			return invalid("invalid_template_upgrade_view", "模板升级包含无效的共享视图设置")
		}
		binding, err := templateUpgradeTreeViewBinding(target, previousByID[item.ID], item.ViewInput)
		if err != nil {
			return err
		}
		item.TreeBinding = binding
		byID[item.ID] = item
		next = append(next, item)
	}
	previousCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, previous,
		indexBy(previousConfig.Types, func(kind Type) string { return kind.ID }), prior)
	if err != nil {
		return err
	}
	nextCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, next,
		indexBy(nextConfig.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	for _, view := range next {
		old := previousByID[view.ID]
		old.Revision = 0
		unchanged := old.ID != "" && sameDefinition(old.ViewInput, view.ViewInput)
		if old.ID != "" && (old.Scope != view.Scope || (old.Scope == viewScopeFixed && old.TypeID != view.TypeID)) {
			return conflict("immutable_template_upgrade_view_scope", "模板升级不能改变共享视图的范围方式或固定范围的工作项类型")
		}
		if err := nextCatalog.validateCriteriaAudience(view.ViewInput); err != nil {
			return err
		}
		nextErr := nextCatalog.validateSaved(view)
		if nextErr != nil && (!unchanged || (!isStaleProjectTreeView(nextErr) && previousCatalog.validateSaved(old) == nil)) {
			return conflict("invalid_template_upgrade_view", "共享视图「"+view.Name+"」与升级后的项目定义不兼容")
		}
		if old.ID == "" && normalizeTemplateViewScope(&view.ViewInput) != nil {
			return invalid("invalid_template_upgrade_view", "新增模板视图只能使用可移植的条件范围")
		}
	}
	if err := scope.checkTemplateUpgradeViewRetirements(ctx, previous, byID); err != nil {
		return err
	}
	previousModules := indexBy(previousConfig.Modules, func(module Module) string { return module.ID })
	for _, module := range nextConfig.Modules {
		if module.DefaultViewID == "" {
			continue
		}
		view := byID[module.DefaultViewID]
		if view.ID == "" || view.TypeID != module.TypeID {
			return invalid("invalid_module_default_view", "模块「"+module.Name+"」的默认视图须为本项目内同类型的共享视图")
		}
		nextErr := nextCatalog.validateSaved(view)
		if nextErr != nil {
			oldModule, oldView := previousModules[module.ID], previousByID[view.ID]
			if oldModule.TypeID != module.TypeID || oldModule.DefaultViewID != view.ID ||
				(!isStaleProjectTreeView(nextErr) && previousCatalog.validateSaved(oldView) == nil) {
				return invalid("invalid_module_default_view", "模块「"+module.Name+"」需要可用的默认视图")
			}
		}
	}
	return nil
}

func (scope configScope) checkTemplateUpgradeViewRetirements(ctx context.Context, previous []SavedView, next map[string]SavedView) error {
	var retiring []string
	for _, view := range previous {
		if next[view.ID].ID != "" {
			continue
		}
		if view.AccessMode == viewAccessRestricted || view.Scope == viewScopeFixed {
			return conflict("template_upgrade_view_in_use", "保留带有本地授权或固定范围的共享视图")
		}
		retiring = append(retiring, view.ID)
	}
	if len(retiring) == 0 {
		return nil
	}
	return scope.requireNoMatch(ctx, "template_upgrade_view_in_use", "保留带有本地授权的共享视图",
		`SELECT EXISTS (
			SELECT 1 FROM project_view_member_grants WHERE (tenant_id,project_id)=($1,$2) AND view_id=ANY($3::text[])
			UNION ALL
			SELECT 1 FROM project_view_group_grants WHERE (tenant_id,project_id)=($1,$2) AND view_id=ANY($3::text[])
		)`, retiring)
}

func templateUpgradeTreeViewBinding(definition *ProjectDefinition, previous SavedView, next ViewInput) (string, error) {
	if previous.Mode == projectViewModeTree && next.Mode == projectViewModeTree && previous.TypeID == next.TypeID &&
		previous.Tree != nil && next.Tree != nil && previous.Tree.TreeID == next.Tree.TreeID && previous.Tree.Depth == next.Tree.Depth {
		return previous.TreeBinding, nil
	}
	return bindProjectTreeView(definition, next)
}

// checkDefinitionViews keeps the project's shared views valid: a definition change may not break
// a view that the current definition supports.
func (scope configScope) checkDefinitionViews(ctx context.Context, previous, next ProjectConfig, prior, target *ProjectDefinition) error {
	views, err := queryRows(ctx, scope.tx, scanView, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND deleted_at IS NULL
		ORDER BY id`, scope.args()...)
	if err != nil || len(views) == 0 {
		return err
	}
	oldCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, views,
		indexBy(previous.Types, func(kind Type) string { return kind.ID }), prior)
	if err != nil {
		return err
	}
	nextCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, views,
		indexBy(next.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	for _, view := range views {
		nextErr := nextCatalog.validateSaved(view)
		if oldCatalog.validateSaved(view) == nil && nextErr != nil && !isStaleProjectTreeView(nextErr) {
			return conflict("project_view_incompatible_with_definition", "新配置会使项目视图「"+view.Name+"」失效，请先修复该视图")
		}
		if err := nextCatalog.validateCriteriaAudience(view.ViewInput); err != nil {
			return err
		}
		if view.Mode == projectViewModeTree {
			if tree, err := resolveProjectTreeView(target, view); err == nil {
				if err := nextCatalog.validateTreeCriteriaAudience(tree, view.ViewInput); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
