package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

func persistProjectGroupMappings(ctx context.Context, tx *sql.Tx, tenantID, projectID string, mappings map[string]string) error {
	if len(mappings) == 0 {
		return nil
	}
	encoded, err := json.Marshal(mappings)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_permission_group_mappings
		(tenant_id, project_id, source_group_id, target_group_id)
		SELECT $1, $2, source, target FROM jsonb_each_text($3::jsonb) AS pairs(source, target)
		WHERE source <> target ORDER BY source`, tenantID, projectID, string(encoded))
	return err
}

// Use one aggregate for both the standalone lookup and the pinned definition read.
const projectGroupMappingsJSON = `SELECT COALESCE(jsonb_object_agg(g.source_group_id, g.target_group_id), '{}'::jsonb)
	FROM project_permission_group_mappings g WHERE g.tenant_id = $1 AND g.project_id = $2`

func loadProjectGroupMappings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (map[string]string, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, projectGroupMappingsJSON, tenantID, projectID).Scan(&raw); err != nil {
		return nil, err
	}
	return decodeProjectGroupMappings(raw)
}

func decodeProjectGroupMappings(raw []byte) (map[string]string, error) {
	if string(raw) == "{}" {
		return nil, nil
	}
	var mappings map[string]string
	err := json.Unmarshal(raw, &mappings)
	return mappings, err
}

func remapProjectDefinitionGroups(definition *SpaceConfiguration, mappings map[string]string) {
	if len(mappings) == 0 {
		return
	}
	for _, groups := range copySpaceDefinitionGroupReferences(definition) {
		if len(*groups) > 0 {
			*groups = remappedTemplateSpaceGroupIDs(*groups, mappings)
		}
	}
}

func remapTemplateModuleGroups(modules []Module, mappings map[string]string) {
	if len(mappings) == 0 {
		return
	}
	for i := range modules {
		if len(modules[i].VisibleGroupIDs) > 0 {
			modules[i].VisibleGroupIDs = remappedTemplateSpaceGroupIDs(modules[i].VisibleGroupIDs, mappings)
		}
	}
}
