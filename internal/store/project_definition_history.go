package store

import (
	"context"
	"database/sql"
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
