package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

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

func (scope configScope) requireViewUnbound(ctx context.Context, viewID string) error {
	return scope.requireNoMatch(ctx, "view_bound_to_module", "此视图用作模块默认视图，请先在项目设置中解除绑定",
		`SELECT EXISTS (SELECT 1 FROM module_defs WHERE tenant_id = $1 AND project_id = $2 AND default_view_id = $3)`, viewID)
}
