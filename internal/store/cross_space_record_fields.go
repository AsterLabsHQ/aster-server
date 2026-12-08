package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"ones.local/backend/internal/crossspacekit"
)

type CrossSpaceFieldValue = crossspacekit.CrossSpaceFieldValue

type CrossSpaceFieldLinkGuard = crossspacekit.CrossSpaceFieldLinkGuard

// The result maps admitted project IDs to their lock mode. A shared date
// source is readable, while only the anchor and explicit targets can be written.
func lockRecordCreationProjects(ctx context.Context, tx *sql.Tx, actor Principal, anchorProjectID string,
	targets map[string]bool, dateSources []string, importBatch bool,
) (map[string]bool, error) {
	writeLocks := make(map[string]bool, len(targets)+len(dateSources)+1)
	for _, projectID := range dateSources {
		writeLocks[projectID] = false
	}
	for projectID := range targets {
		writeLocks[projectID] = true
	}
	writeLocks[anchorProjectID] = true
	ids := slices.Sorted(maps.Keys(writeLocks))

	projects, identity, member := crossSpaceAccessibleProjects(actor)
	join, active := `JOIN`, `p.deleted_at IS NULL`
	if importBatch {
		// The queued session's anchor is reauthorized after the project lock.
		join, active = `LEFT JOIN`, `project_scope_is_active(p.tenant_id, p.id)`
	}
	query := `WITH ` + projects + ` SELECT p.id FROM projects p ` + join + ` accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND ` + active + `
		AND (p.id = $4 OR peer.editor OR ($5::boolean AND peer.id IS NOT NULL))
		AND (` + member + ` = '' OR EXISTS (SELECT 1 FROM tenant_members m WHERE m.tenant_id = $1 AND m.id = ` + member + ` AND m.disabled_at IS NULL))
		ORDER BY p.id COLLATE "C"`
	locked := make(map[string]bool, len(ids))
	// Lock consecutive projects with the same mode as one batch. Splitting
	// into all writers and all readers would invert reciprocal creates.
	for start := 0; start < len(ids); {
		write := writeLocks[ids[start]]
		end := start + 1
		for end < len(ids) && writeLocks[ids[end]] == write {
			end++
		}
		mode := ` FOR SHARE OF p`
		if write {
			mode = ` FOR UPDATE OF p`
		}
		admitted, err := queryRows(ctx, tx, scanRecordCreationProjectID, query+mode,
			actor.TenantID, identity, ids[start:end], anchorProjectID, !write)
		if err != nil {
			return nil, err
		}
		for _, id := range admitted {
			locked[id] = write
		}
		start = end
	}
	return locked, nil
}

func scanRecordCreationProjectID(row scanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func hasRequiredCrossSpaceField(kind ProjectWorkItemType, workflowID string) bool {
	return slices.ContainsFunc(kind.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) bool {
		return field.RequiredOnCreate && field.Applies("create", workflowID)
	})
}

func crossSpaceFieldRelationIDs(bindings []ProjectCrossSpaceFieldBinding, typeID string) map[string]string {
	return crossspacekit.FieldRelationIDs(bindings, typeID)
}
