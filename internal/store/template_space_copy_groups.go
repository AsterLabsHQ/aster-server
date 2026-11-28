package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

type TemplateSpaceCopyGroup struct {
	SourceGroupID   string `json:"sourceGroupId"`
	SourceName      string `json:"sourceName"`
	TargetGroupID   string `json:"targetGroupId"`
	TargetName      string `json:"targetName"`
	TargetActive    bool   `json:"targetActive"`
	MappingRequired bool   `json:"mappingRequired,omitempty"`
}

func remapTemplateSpaceCopyGroups(ctx context.Context, tx *sql.Tx, tenantID, sourceSpaceID string, contents *projectTemplateContents, mappings map[string]string, write bool) ([]TemplateSpaceCopyGroup, error) {
	if contents.release == nil {
		return nil, invalid("invalid_template_group_mapping", "模板须引用已发布的空间配置")
	}
	candidate := *contents
	references := copyTemplateSpaceGroupReferences(&candidate)
	sources := make(map[string]struct{})
	for _, ids := range references {
		for _, id := range *ids {
			sources[id] = struct{}{}
		}
	}
	lookupIDs := maps.Clone(sources)
	for source, target := range mappings {
		if _, used := sources[source]; !used || !configIdentifier.MatchString(target) {
			return nil, invalid("invalid_template_group_mapping", "权限组映射须指定模板实际使用的组与有效的目标权限组")
		}
		lookupIDs[target] = struct{}{}
	}
	preview := make([]TemplateSpaceCopyGroup, 0, len(sources))
	if len(lookupIDs) == 0 {
		return preview, nil
	}
	rows, err := queryRows(ctx, tx, scanTenantPermissionGroup, `SELECT `+permissionGroupColumns+` FROM tenant_permission_groups
		WHERE tenant_id = $1 AND id = ANY($2::text[]) AND (space_id IS NULL OR space_id = $3)`,
		tenantID, slices.Sorted(maps.Keys(lookupIDs)), sourceSpaceID)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(lookupIDs) {
		return nil, invalid("invalid_template_group_mapping", "来源和目标权限组须在各自的配置范围内可用")
	}
	groups := indexBy(rows, func(group TenantPermissionGroupSummary) string { return group.ID })
	for _, sourceID := range slices.Sorted(maps.Keys(sources)) {
		source := groups[sourceID]
		targetID, explicit := mappings[sourceID]
		if source.SpaceID != "" && !explicit {
			if write {
				return nil, invalid("invalid_template_group_mapping", "复制到新空间时须为每个来源空间自定义组明确选择租户全局组")
			}
			preview = append(preview, TemplateSpaceCopyGroup{
				SourceGroupID: source.ID, SourceName: source.Name, MappingRequired: true,
			})
			continue
		}
		if !explicit {
			targetID = sourceID
		}
		target := groups[targetID]
		if target.SpaceID != "" {
			return nil, invalid("invalid_template_group_mapping", "复制到新空间的目标权限组须为租户全局组")
		}
		preview = append(preview, TemplateSpaceCopyGroup{
			SourceGroupID: source.ID, SourceName: source.Name,
			TargetGroupID: target.ID, TargetName: target.Name, TargetActive: target.Active,
		})
	}
	for _, ids := range references {
		if len(*ids) == 0 {
			continue
		}
		*ids = remappedTemplateSpaceGroupIDs(*ids, mappings)
	}
	candidate.config.Types = materializeProjectRelease(*candidate.release).Types
	*contents = candidate
	return preview, nil
}

// Clone the structures that contain group references so remapping cannot change the source release.
func copyTemplateSpaceGroupReferences(contents *projectTemplateContents) []*[]string {
	release := *contents.release
	contents.release = &release
	contents.config.Modules = slices.Clone(contents.config.Modules)
	references := copySpaceDefinitionGroupReferences(&release.Configuration)
	for i := range contents.config.Modules {
		references = append(references, &contents.config.Modules[i].VisibleGroupIDs)
	}
	return references
}

func copySpaceDefinitionGroupReferences(definition *SpaceConfiguration) []*[]string {
	definition.Types = slices.Clone(definition.Types)
	var references []*[]string
	for i := range definition.Types {
		kind := &definition.Types[i]
		references = append(references, &kind.ReadGroupIDs)
		kind.VisibilityRules = cloneWorkItemVisibilityRules(kind.VisibilityRules)
		for j := range kind.VisibilityRules {
			references = append(references, &kind.VisibilityRules[j].GroupIDs)
		}
		kind.FieldBindings = slices.Clone(kind.FieldBindings)
		for j := range kind.FieldBindings {
			binding := &kind.FieldBindings[j]
			references = append(references, &binding.ReadGroupIDs, &binding.WriteGroupIDs)
		}
		if kind.ActionPolicy != nil {
			policy := *kind.ActionPolicy
			kind.ActionPolicy = &policy
			for _, rule := range policy.ruleSlots() {
				if *rule != nil {
					copied := **rule
					*rule = &copied
					references = append(references, &copied.GroupIDs)
				}
			}
		}
	}
	return references
}

func templateSpaceMappedGroupID(id string, mappings map[string]string) string {
	if target, replaced := mappings[id]; replaced {
		return target
	}
	return id
}

func remappedTemplateSpaceGroupIDs(ids []string, mappings map[string]string) []string {
	result := make([]string, len(ids))
	for i, id := range ids {
		result[i] = templateSpaceMappedGroupID(id, mappings)
	}
	slices.Sort(result)
	return slices.Compact(result)
}
