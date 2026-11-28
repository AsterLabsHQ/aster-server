package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
)

type PermissionGroupUsageReference struct {
	TypeID     string `json:"typeId,omitempty"`
	TypeName   string `json:"typeName,omitempty"`
	TargetKind string `json:"targetKind"`
	TargetID   string `json:"targetId"`
	TargetName string `json:"targetName"`
	Permission string `json:"permission"`
}

// The source was selected and authorized in this read-only snapshot. Only its
// saved configuration is inspected here, including current project projections.
func loadPermissionGroupUsageReferences(ctx context.Context, tx *sql.Tx, tenantID, spaceID, groupID string,
	source PermissionGroupUsageSource,
) ([]PermissionGroupUsageReference, error) {
	collector := permissionGroupUsageCollector{groupID: groupID, references: []PermissionGroupUsageReference{}}
	switch {
	case source.Kind == "space" && source.ID == spaceID && source.State == "draft":
		config, err := scanSpaceDraft(tx.QueryRowContext(ctx, `SELECT revision,snapshot FROM space_config_drafts
			WHERE (tenant_id,space_id,revision)=($1,$2,$3)`, tenantID, spaceID, source.Revision))
		if err != nil {
			return nil, err
		}
		collector.addDefinition(config, nil)
	case source.Kind == "space" && source.ID == spaceID && source.State == "published":
		release, err := loadScopedSpaceRelease(ctx, tx, tenantID, spaceID, source.Revision)
		if err != nil {
			return nil, err
		}
		collector.addDefinition(release.Configuration, nil)
	case source.Kind == "project" && source.State == "draft":
		config, err := scanSpaceDraft(tx.QueryRowContext(ctx, `SELECT revision,snapshot FROM project_definition_drafts
			WHERE (tenant_id,project_id,revision)=($1,$2,$3)`, tenantID, source.ID, source.Revision))
		if err != nil {
			return nil, err
		}
		collector.addDefinition(config, nil)
	case source.Kind == "project" && source.State == "current":
		// The current type, field and module rows contain the effective IDs
		// after any space or template group remapping during publication.
		types, err := loadProjectTypes(ctx, tx, tenantID, source.ID)
		if err != nil {
			return nil, err
		}
		modules, err := loadProjectModules(ctx, tx, tenantID, source.ID)
		if err != nil {
			return nil, err
		}
		collector.addProjectConfig(types, modules)
	case source.Kind == "template" && (source.State == "draft" || source.State == "published"):
		contents, err := loadPermissionGroupUsageTemplate(ctx, tx, tenantID, spaceID, source)
		if err != nil {
			return nil, err
		}
		collector.addDefinition(contents.release.Configuration, contents.config.Modules)
	default:
		return nil, fmt.Errorf("unsupported permission group usage source kind or state: %q %q", source.Kind, source.State)
	}
	slices.SortFunc(collector.references, func(a, b PermissionGroupUsageReference) int {
		return cmp.Or(cmp.Compare(a.TypeID, b.TypeID), cmp.Compare(a.TargetKind, b.TargetKind),
			cmp.Compare(a.TargetID, b.TargetID), cmp.Compare(a.Permission, b.Permission))
	})
	return collector.references, nil
}

func loadPermissionGroupUsageTemplate(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	source PermissionGroupUsageSource,
) (projectTemplateContents, error) {
	query := `SELECT COALESCE(space_release_revision,0),snapshot FROM project_template_revisions
		WHERE (tenant_id,space_id,template_id,revision)=($1,$2,$3,$4)`
	if source.State == "draft" {
		query = `SELECT COALESCE(space_release_revision,0),snapshot FROM project_template_drafts
			WHERE (tenant_id,space_id,template_id,draft_revision)=($1,$2,$3,$4)`
	}
	var spaceReleaseRevision int64
	var snapshot []byte
	if err := tx.QueryRowContext(ctx, query, tenantID, spaceID, source.ID, source.Revision).Scan(&spaceReleaseRevision, &snapshot); err != nil {
		return projectTemplateContents{}, err
	}
	return decodeProjectTemplateSnapshot(ctx, tx, tenantID, spaceID, spaceReleaseRevision, snapshot)
}

type permissionGroupUsageCollector struct {
	groupID    string
	references []PermissionGroupUsageReference
}

func (c *permissionGroupUsageCollector) addDefinition(definition SpaceConfiguration, modules []Module) {
	fieldNames := make(map[string]string, len(definition.Fields))
	for _, field := range definition.Fields {
		fieldNames[field.ID] = field.Name
	}
	typeNames := make(map[string]string, len(definition.Types))
	for _, kind := range definition.Types {
		typeNames[kind.ID] = kind.Name
		c.addType(kind.ID, kind.Name, kind.ReadGroupIDs, kind.VisibilityRules, kind.ActionPolicy)
		for _, field := range kind.FieldBindings {
			c.addField(kind.ID, kind.Name, field.FieldID, fieldNames[field.FieldID], field.ReadGroupIDs, field.WriteGroupIDs)
		}
	}
	c.addModules(modules, typeNames)
}

func (c *permissionGroupUsageCollector) addProjectConfig(types []Type, modules []Module) {
	typeNames := make(map[string]string, len(types))
	for _, kind := range types {
		typeNames[kind.ID] = kind.Name
		c.addType(kind.ID, kind.Name, kind.ReadGroupIDs, kind.VisibilityRules, kind.ActionPolicy)
		for _, field := range kind.Fields {
			c.addField(kind.ID, kind.Name, field.ID, field.Name, field.ReadGroupIDs, field.WriteGroupIDs)
		}
	}
	c.addModules(modules, typeNames)
}

func (c *permissionGroupUsageCollector) addType(typeID, typeName string, readGroups []string,
	visibility []WorkItemVisibilityRule, policy *WorkItemActionPolicy,
) {
	c.add(typeID, typeName, "work_item_type", typeID, typeName, "type_read", readGroups)
	for _, rule := range visibility {
		c.add(typeID, typeName, "visibility_rule", rule.ID, rule.Name, "conditional_row_visibility", rule.GroupIDs)
	}
	if policy == nil {
		return
	}
	for _, action := range []struct {
		permission string
		rule       *WorkItemActionRule
	}{
		{"create", policy.Create}, {"update", policy.Update}, {"batch_update", policy.BatchUpdate},
		{"export", policy.Export}, {"transition", policy.Transition}, {"archive", policy.Archive}, {"restore", policy.Restore},
		{"delete", policy.Delete}, {"recover", policy.Recover},
		{"team_work_time", policy.TeamWorkTime},
		{"team_workload", policy.TeamWorkload},
	} {
		if action.rule != nil {
			c.add(typeID, typeName, "work_item_type", typeID, typeName, action.permission, action.rule.GroupIDs)
		}
	}
}

func (c *permissionGroupUsageCollector) addField(typeID, typeName, fieldID, fieldName string, readGroups, writeGroups []string) {
	c.add(typeID, typeName, "field", fieldID, fieldName, "field_read", readGroups)
	c.add(typeID, typeName, "field", fieldID, fieldName, "field_write", writeGroups)
}

func (c *permissionGroupUsageCollector) addModules(modules []Module, typeNames map[string]string) {
	for _, module := range modules {
		c.add(module.TypeID, typeNames[module.TypeID], "module", module.ID, module.Name, "module_visibility", module.VisibleGroupIDs)
	}
}

func (c *permissionGroupUsageCollector) add(typeID, typeName, targetKind, targetID, targetName, permission string, groups []string) {
	if !slices.Contains(groups, c.groupID) {
		return
	}
	c.references = append(c.references, PermissionGroupUsageReference{
		TypeID: typeID, TypeName: cmp.Or(typeName, typeID), TargetKind: targetKind,
		TargetID: targetID, TargetName: cmp.Or(targetName, targetID), Permission: permission,
	})
}
