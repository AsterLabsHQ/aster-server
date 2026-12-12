package definition

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"ones.local/backend/internal/definitionkit/configengine"
)

type PermissionGroupUsageReference struct {
	TypeID     string `json:"typeId,omitempty"`
	TypeName   string `json:"typeName,omitempty"`
	TargetKind string `json:"targetKind"`
	TargetID   string `json:"targetId"`
	TargetName string `json:"targetName"`
	Permission string `json:"permission"`
}

// Read only the group references and labels from another definition aggregate.
type permissionGroupUsageSnapshot struct {
	Definition permissionGroupUsageDefinition `json:"definition"`
	Modules    []permissionGroupUsageModule   `json:"modules"`
}

type permissionGroupUsageDefinition struct {
	Types  []permissionGroupUsageType  `json:"types"`
	Fields []permissionGroupUsageLabel `json:"fields"`
}

type permissionGroupUsageLabel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type permissionGroupUsageType struct {
	MediaFieldPolicy *permissionGroupUsageField `json:"mediaFieldPolicy"`
	permissionGroupUsageLabel
	ReadGroupIDs    []string                            `json:"readGroupIds"`
	VisibilityRules []permissionGroupUsageVisibility    `json:"visibilityRules"`
	ActionPolicy    map[string]permissionGroupUsageRule `json:"actionPolicy"`
	FieldBindings   []permissionGroupUsageField         `json:"fieldBindings"`
}

type permissionGroupUsageRule struct {
	GroupIDs []string `json:"groupIds"`
}

type permissionGroupUsageVisibility struct {
	permissionGroupUsageLabel
	permissionGroupUsageRule
}

type permissionGroupUsageField struct {
	ID            string   `json:"fieldId"`
	Name          string   `json:"name"`
	ReadGroupIDs  []string `json:"readGroupIds"`
	WriteGroupIDs []string `json:"writeGroupIds"`
}

type permissionGroupUsageModule struct {
	permissionGroupUsageLabel
	TypeID          string   `json:"typeId"`
	VisibleGroupIDs []string `json:"visibleGroupIds"`
}

// The source was selected and authorized in this read-only snapshot. Only its
// saved configuration is inspected here, including current project projections.
func loadPermissionGroupUsageReferences(ctx context.Context, tx *sql.Tx, tenantID, spaceID, groupID string,
	source PermissionGroupUsageSource,
) ([]PermissionGroupUsageReference, error) {
	configuration, err := readPermissionGroupUsageSnapshot(ctx, tx, tenantID, spaceID, source)
	if err != nil {
		return nil, err
	}
	references := collectPermissionGroupUsage(configuration, groupID)
	slices.SortFunc(references, func(a, b PermissionGroupUsageReference) int {
		return cmp.Or(cmp.Compare(a.TypeID, b.TypeID), cmp.Compare(a.TargetKind, b.TargetKind),
			cmp.Compare(a.TargetID, b.TargetID), cmp.Compare(a.Permission, b.Permission))
	})
	return references, nil
}

func readPermissionGroupUsageSnapshot(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	source PermissionGroupUsageSource,
) (permissionGroupUsageSnapshot, error) {
	var configuration permissionGroupUsageSnapshot
	var snapshot []byte
	switch {
	case source.Kind == "project" && source.State == "draft":
		if err := tx.QueryRowContext(ctx, `SELECT snapshot FROM project_definition_drafts
			WHERE (tenant_id,project_id,revision)=($1,$2,$3)`, tenantID, source.ID, source.Revision).Scan(&snapshot); err != nil {
			return configuration, err
		}
		err := json.Unmarshal(snapshot, &configuration.Definition)
		return configuration, err
	case source.Kind == "project" && source.State == "current":
		return readCurrentProjectPermissionGroupUsage(ctx, tx, tenantID, source.ID)
	case source.Kind == "template" && source.State == "draft":
		if err := tx.QueryRowContext(ctx, `SELECT snapshot FROM project_template_drafts
			WHERE (tenant_id,space_id,template_id,draft_revision)=($1,$2,$3,$4)`,
			tenantID, spaceID, source.ID, source.Revision).Scan(&snapshot); err != nil {
			return configuration, err
		}
	case source.Kind == "template" && source.State == "published":
		if err := tx.QueryRowContext(ctx, `SELECT snapshot FROM project_template_revisions
			WHERE (tenant_id,space_id,template_id,revision)=($1,$2,$3,$4)`,
			tenantID, spaceID, source.ID, source.Revision).Scan(&snapshot); err != nil {
			return configuration, err
		}
	default:
		return configuration, fmt.Errorf("unsupported permission group usage source kind or state: %q %q", source.Kind, source.State)
	}
	err := json.Unmarshal(snapshot, &configuration)
	return configuration, err
}

func readCurrentProjectPermissionGroupUsage(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (permissionGroupUsageSnapshot, error) {
	var configuration permissionGroupUsageSnapshot
	rows, err := tx.QueryContext(ctx, `SELECT jsonb_build_object('id', t.id, 'name', t.name,
		'readGroupIds', t.read_group_ids, 'visibilityRules', t.visibility_rules, 'actionPolicy', t.action_policy,
		'fieldBindings', COALESCE((
			SELECT jsonb_agg(jsonb_build_object('fieldId', f.id, 'name', f.name, 'readGroupIds', f.read_group_ids,
				'writeGroupIds', f.write_group_ids) ORDER BY f.position, f.id)
			FROM field_defs f WHERE (f.tenant_id,f.project_id,f.type_id)=(t.tenant_id,t.project_id,t.id)
		), '[]'::jsonb))
		FROM entity_types t WHERE (t.tenant_id,t.project_id)=($1,$2)
		ORDER BY t.position,t.id`, tenantID, projectID)
	configuration.Definition.Types, err = querySpaceRows(rows, err, scanPermissionGroupUsageJSON[permissionGroupUsageType])
	if err != nil {
		return configuration, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT jsonb_build_object('id', id, 'typeId', type_id, 'name', name,
		'visibleGroupIds', visible_group_ids)
		FROM module_defs WHERE (tenant_id,project_id)=($1,$2) ORDER BY position,id`, tenantID, projectID)
	configuration.Modules, err = querySpaceRows(rows, err, scanPermissionGroupUsageJSON[permissionGroupUsageModule])
	return configuration, err
}

func scanPermissionGroupUsageJSON[T any](row scanner) (T, error) {
	var value T
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		return value, err
	}
	err := json.Unmarshal(raw, &value)
	return value, err
}

func collectPermissionGroupUsage(configuration permissionGroupUsageSnapshot, groupID string) []PermissionGroupUsageReference {
	collector := permissionGroupUsageCollector{groupID: groupID, references: []PermissionGroupUsageReference{}}
	fieldNames := make(map[string]string, len(configuration.Definition.Fields))
	for _, field := range configuration.Definition.Fields {
		fieldNames[field.ID] = field.Name
	}
	typeNames := make(map[string]string, len(configuration.Definition.Types))
	for _, kind := range configuration.Definition.Types {
		typeNames[kind.ID] = kind.Name
		collector.addType(kind)
		if p := kind.MediaFieldPolicy; p != nil {
			collector.add(kind.ID, kind.Name, "field", configengine.MediaFieldID, configengine.MediaFieldName, "field_read", p.ReadGroupIDs)
			collector.add(kind.ID, kind.Name, "field", configengine.MediaFieldID, configengine.MediaFieldName, "field_write", p.WriteGroupIDs)
		}
		for _, field := range kind.FieldBindings {
			name := cmp.Or(field.Name, fieldNames[field.ID])
			collector.add(kind.ID, kind.Name, "field", field.ID, name, "field_read", field.ReadGroupIDs)
			collector.add(kind.ID, kind.Name, "field", field.ID, name, "field_write", field.WriteGroupIDs)
		}
	}
	for _, module := range configuration.Modules {
		collector.add(module.TypeID, typeNames[module.TypeID], "module", module.ID, module.Name, "module_visibility", module.VisibleGroupIDs)
	}
	return collector.references
}

type permissionGroupUsageCollector struct {
	groupID    string
	references []PermissionGroupUsageReference
}

func (c *permissionGroupUsageCollector) addType(kind permissionGroupUsageType) {
	c.add(kind.ID, kind.Name, "work_item_type", kind.ID, kind.Name, "type_read", kind.ReadGroupIDs)
	for _, rule := range kind.VisibilityRules {
		c.add(kind.ID, kind.Name, "visibility_rule", rule.ID, rule.Name, "conditional_row_visibility", rule.GroupIDs)
	}
	for _, action := range [...]struct{ key, permission string }{
		{"create", "create"}, {"update", "update"}, {"batchUpdate", "batch_update"},
		{"export", "export"}, {"transition", "transition"}, {"archive", "archive"}, {"restore", "restore"},
		{"delete", "delete"}, {"recover", "recover"}, {"teamWorkTime", "team_work_time"}, {"teamWorkload", "team_workload"},
	} {
		c.add(kind.ID, kind.Name, "work_item_type", kind.ID, kind.Name, action.permission, kind.ActionPolicy[action.key].GroupIDs)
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
