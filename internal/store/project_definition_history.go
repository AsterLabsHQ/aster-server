package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// A definition version is a configuration revision that changed the definition: the project's
// first revision, copied from its template, and every publication of a definition draft.
const projectDefinitionVersionSQL = `(revision = 1 OR definition_draft_revision IS NOT NULL)`

// The expressions are static SQL supplied by callers.
func projectDefinitionRevisionSQL(tenantID, projectID, projectRevision string) string {
	return `COALESCE((SELECT revision FROM project_config_revisions
		WHERE (tenant_id, project_id) = (` + tenantID + `, ` + projectID + `)
		AND revision <= ` + projectRevision + ` AND ` + projectDefinitionVersionSQL + `
		ORDER BY revision DESC LIMIT 1), 0)`
}

// currentProjectDefinitionRevision returns the definition version a configuration revision runs on.
func currentProjectDefinitionRevision(ctx context.Context, tx *sql.Tx, tenantID, projectID string, projectRevision int64) (int64, error) {
	if projectRevision == 0 {
		return 0, nil
	}
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT `+projectDefinitionRevisionSQL("$1", "$2", "$3"),
		tenantID, projectID, projectRevision).Scan(&revision)
	return revision, err
}

func compareProjectDefinitionHistory(previous, next ProjectDefinition) ([]ProjectDefinitionReleaseChange, error) {
	changes, _, _ := diffProjectDefinitions(previous, next)
	result := make([]ProjectDefinitionReleaseChange, 0, len(changes))
	if len(changes) == 0 {
		return result, nil
	}
	oldCatalog := definitionComponentIndex(projectImportComponents(previous))
	newCatalog := definitionComponentIndex(projectImportComponents(next))
	for _, change := range changes {
		ref := ProjectTemplateImportReference{Kind: change.Kind, ID: change.ID}
		switch ref.Kind {
		case "node_resource":
			ref.Kind = projectDefinitionNodeResource
		case "task_resource":
			ref.Kind = projectDefinitionTaskResource
		case "review_element":
			ref.Kind = projectDefinitionReviewElement
		case "aggregate_field":
			ref.Kind = projectDefinitionAggregateField
		case "hierarchy_tree":
			ref.Kind = projectDefinitionHierarchyTree
		}
		item := ProjectDefinitionReleaseChange{ProjectDefinitionPublishChange: change}
		var err error
		if old, exists := oldCatalog[ref]; exists {
			item.Before, err = json.Marshal(old.Definition)
			if err != nil {
				return nil, err
			}
		}
		if updated, exists := newCatalog[ref]; exists {
			item.After, err = json.Marshal(updated.Definition)
			if err != nil {
				return nil, err
			}
		}
		result = append(result, item)
	}
	return result, nil
}
