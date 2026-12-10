package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/definitionkit/configengine"
)

func readViewCatalog(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []SavedView) (configengine.ViewCatalog, error) {
	for _, view := range views {
		if view.TypeID == "" {
			continue
		}
		types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		return readViewCatalogForTypes(ctx, tx, tenantID, projectID, views, types)
	}
	return readViewCatalogForTypes(ctx, tx, tenantID, projectID, views, nil)
}

func readViewCatalogForTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []SavedView, types []Type) (configengine.ViewCatalog, error) {
	byType := indexBy(types, func(kind Type) string { return kind.ID })
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT current_config_revision FROM projects WHERE tenant_id = $1 AND id = $2`,
		tenantID, projectID).Scan(&revision); err != nil {
		return configengine.ViewCatalog{}, err
	}
	var definition *ProjectDefinition
	if revision > 0 {
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		definition = &loaded
	}
	return readViewCatalogAtRelease(ctx, tx, tenantID, projectID, views, byType, definition)
}

func readViewCatalogAtRelease(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []SavedView, types map[string]Type, definition *ProjectDefinition) (configengine.ViewCatalog, error) {
	result := configengine.ViewCatalog{Definition: definition, Types: types, WorkflowStatuses: configengine.ViewWorkflowStatuses(definition)}
	var withAssignee bool
	var lineIDs []string
	var unresolved []string
	for _, view := range views {
		withAssignee = withAssignee || view.AssigneeID != "" || len(view.Schedule.Assignees()) != 0
		if view.BusinessLineFilter != nil {
			lineIDs = append(lineIDs, view.BusinessLineFilter.LineIDs...)
		}
		kind, ok := result.Types[view.TypeID]
		if ok && view.StatusID != "" && !configengine.WorkflowHasStatus(kind.Workflow, view.StatusID) && !result.WorkflowStatuses[view.TypeID][view.StatusID] {
			unresolved = append(unresolved, view.TypeID)
		}
	}
	if len(unresolved) > 0 {
		historical, err := historicalViewStatuses(ctx, tx, tenantID, projectID, unresolved)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		result.Historical = historical
	}
	if withAssignee {
		members, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT member_id FROM project_members WHERE tenant_id = $1 AND project_id = $2`, tenantID, projectID)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		result.Members = make(map[string]bool, len(members))
		for _, id := range members {
			result.Members[id] = true
		}
	}
	if len(lineIDs) > 0 {
		lines, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT line.id FROM projects project JOIN space_business_lines line
			ON (line.tenant_id, line.space_id) = (project.tenant_id, project.space_id)
			WHERE (project.tenant_id, project.id) = ($1, $2) AND line.id = ANY($3::text[])`,
			tenantID, projectID, lineIDs)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		result.BusinessLineIDs = make(map[string]bool, len(lines))
		for _, id := range lines {
			result.BusinessLineIDs[id] = true
		}
	}
	return result, nil
}

func historicalViewStatuses(ctx context.Context, tx *sql.Tx, tenantID, projectID string, typeIDs []string) (map[string]map[string]bool, error) {
	type statusRef struct{ typeID, statusID string }
	items, err := queryRows(ctx, tx, func(row scanner) (statusRef, error) {
		var ref statusRef
		err := row.Scan(&ref.typeID, &ref.statusID)
		return ref, err
	}, `SELECT DISTINCT pinned.type_id, status->>'id'
		FROM (
			SELECT DISTINCT type_id, flow_config_revision, flow_key FROM records
			WHERE tenant_id = $1 AND project_id = $2 AND type_id = ANY($3::text[]) AND archived_at IS NULL
		) pinned
		JOIN project_record_flows actual ON (actual.tenant_id, actual.project_id, actual.config_revision, actual.type_id, actual.flow_key)
			= ($1, $2, pinned.flow_config_revision, pinned.type_id, pinned.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(actual.snapshot->'statuses') status`,
		tenantID, projectID, typeIDs)
	if err != nil {
		return nil, err
	}
	result := map[string]map[string]bool{}
	for _, item := range items {
		if result[item.typeID] == nil {
			result[item.typeID] = map[string]bool{}
		}
		result[item.typeID][item.statusID] = true
	}
	return result, nil
}
