package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

func normalizePermissionGroupIDs(ids []string) ([]string, error) {
	if !validDefinitionIDs(ids, 80) {
		return nil, invalid("invalid_permission_group_references", "权限组须使用有效且不重复的标识，最多 80 个")
	}
	return slices.Sorted(slices.Values(ids)), nil
}

func normalizeFieldAccessGroups(read, write []string) ([]string, []string, error) {
	read, err := normalizePermissionGroupIDs(read)
	if err != nil {
		return nil, nil, err
	}
	write, err = normalizePermissionGroupIDs(write)
	return read, write, err
}

func validatePermissionGroupReferences(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, ids []string) (bool, error) {
	if len(ids) == 0 {
		return true, nil
	}
	unique := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		unique[id] = struct{}{}
	}
	var existing int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_permission_groups
		WHERE tenant_id = $1 AND id = ANY($2::text[]) AND (space_id IS NULL OR space_id = $3)`, tenantID, slices.Collect(maps.Keys(unique)), spaceID).Scan(&existing)
	return existing == len(unique), err
}

func validateSpaceReadWriteGroupReferences(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, configuration ProjectDefinition) error {
	var ids []string
	visitSpaceReadWriteGroupReferences(configuration, func(_ ProjectWorkItemType, _, _ string, sourceIDs []string) {
		ids = append(ids, sourceIDs...)
	})
	valid, err := validatePermissionGroupReferences(ctx, tx, tenantID, spaceID, ids)
	if err == nil && !valid {
		return invalidSpaceReadWriteGroupReferences()
	}
	return err
}

func visitSpaceReadWriteGroupReferences(configuration ProjectDefinition, visit func(kind ProjectWorkItemType, itemID, itemName string, ids []string)) {
	for _, kind := range configuration.Types {
		visit(kind, "", "", kind.ReadGroupIDs)
		for _, rule := range kind.VisibilityRules {
			visit(kind, rule.ID, rule.Name, rule.GroupIDs)
		}
		for _, field := range kind.FieldBindings {
			visit(kind, field.FieldID, "", field.ReadGroupIDs)
			visit(kind, field.FieldID, "", field.WriteGroupIDs)
		}
	}
}

func invalidSpaceReadWriteGroupReferences() error {
	return invalid("invalid_permission_group_references", "工作项与字段权限组须为当前租户的全局组或当前空间的自定义组")
}
