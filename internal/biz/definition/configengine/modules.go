package configengine

import (
	"slices"
	"strings"
)

const MaxProjectModules = 160

func NormalizeModules(modules []Module, types map[string]Type) error {
	if len(modules) > MaxProjectModules {
		return invalid("invalid_module", "项目最多可设置 160 个模块")
	}
	seen := make(map[string]bool, len(modules))
	for i := range modules {
		if err := NormalizeModule(&modules[i], types, seen); err != nil {
			return err
		}
	}
	return nil
}

func NormalizeModule(module *Module, types map[string]Type, seen map[string]bool) error {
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
	groups, err := NormalizePermissionGroupIDs(module.VisibleGroupIDs)
	if err != nil {
		return invalid("invalid_module_visibility", "模块可见权限组须提供有效且不重复的标识")
	}
	module.VisibleGroupIDs = groups
	return nil
}

func KeepModulesForTypes(modules []Module, types []Type) []Module {
	kinds := indexBy(types, func(kind Type) string { return kind.ID })
	result := make([]Module, 0, len(modules))
	for _, module := range modules {
		if _, exists := kinds[module.TypeID]; exists {
			result = append(result, module)
		}
	}
	return result
}

func ModuleVisibilityGroupIDs(modules []Module) []string {
	var groups []string
	for _, module := range modules {
		groups = append(groups, module.VisibleGroupIDs...)
	}
	slices.Sort(groups)
	return slices.Compact(groups)
}

func ModuleVisibilityGroupOwnershipError() error {
	return invalid("invalid_module_visibility", "模块可见权限组须为当前租户的全局组或当前空间的自定义组")
}

func FilterModulesByGroups(modules []Module, memberGroups []string) []Module {
	if !slices.ContainsFunc(modules, func(module Module) bool { return len(module.VisibleGroupIDs) > 0 }) {
		return modules
	}
	visible := make([]Module, 0, len(modules))
	for _, module := range modules {
		if len(module.VisibleGroupIDs) == 0 || slices.ContainsFunc(module.VisibleGroupIDs, func(group string) bool {
			return slices.Contains(memberGroups, group)
		}) {
			visible = append(visible, module)
		}
	}
	return visible
}

func ModuleDefaultViewIDs(modules []Module) []string {
	var ids []string
	for _, module := range modules {
		if module.DefaultViewID != "" {
			ids = append(ids, module.DefaultViewID)
		}
	}
	return ids
}
