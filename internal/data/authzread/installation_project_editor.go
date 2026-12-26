package authzread

import (
	"context"
	"database/sql"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const projectEditorGrantFrom = ` FROM projects p JOIN application_project_grants g ON (g.tenant_id,g.project_id)=(p.tenant_id,p.id)
	JOIN application_installations i ON (i.tenant_id,i.id)=(g.tenant_id,g.installation_id)
	WHERE (p.tenant_id,p.id)=($1,$2) AND project_scope_is_active(p.tenant_id,p.id)
	AND i.revoked_at IS NULL AND g.role='editor' AND $3::text[] <@ i.authorized_scopes`

type ApplicationProjectEditorGrant struct {
	ApplicationID        string
	AuthorizationID      int64
	ProjectRevision      int64
	AssignmentGeneration int64
}

// ReadApplicationProjectEditorGrant requires the exact saved authorization when
// authorizationID is nonzero. Mutating callers hold the project lock first.
func ReadApplicationProjectEditorGrant(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string,
	scopes []string, authorizationID int64, lock bool,
) (ApplicationProjectEditorGrant, error) {
	const query = `SELECT i.application_id,g.authorization_id,COALESCE(p.current_config_revision,0),
		CASE WHEN g.automation_assign THEN g.assignment_generation ELSE 0 END` + projectEditorGrantFrom +
		` AND i.id=$4 AND ($5::bigint=0 OR g.authorization_id=$5)`
	var row *sql.Row
	if lock {
		row = tx.QueryRowContext(ctx, query+` FOR SHARE OF i`, tenantID, projectID, scopes, installationID, authorizationID)
	} else {
		row = tx.QueryRowContext(ctx, query, tenantID, projectID, scopes, installationID, authorizationID)
	}
	var grant ApplicationProjectEditorGrant
	err := row.Scan(&grant.ApplicationID, &grant.AuthorizationID, &grant.ProjectRevision, &grant.AssignmentGeneration)
	if err != nil || !lock {
		return grant, err
	}
	// Grant writers lock the installation before the precise grant row.
	err = tx.QueryRowContext(ctx, `SELECT authorization_id,CASE WHEN automation_assign THEN assignment_generation ELSE 0 END
		FROM application_project_grants
		WHERE (tenant_id,project_id,installation_id,authorization_id)=($1,$2,$3,$4)
		AND role='editor' FOR SHARE`, tenantID, projectID, installationID, grant.AuthorizationID).
		Scan(&grant.AuthorizationID, &grant.AssignmentGeneration)
	return grant, err
}

type ApplicationProjectEditor struct {
	ID               string
	Name             string
	AutomationAssign bool
}

func ListApplicationProjectEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, scopes []string) ([]ApplicationProjectEditor, error) {
	rows, err := tx.QueryContext(ctx, `SELECT i.id,(SELECT name FROM applications WHERE id=i.application_id) AS name,g.automation_assign`+
		projectEditorGrantFrom+` ORDER BY name,i.id`, tenantID, projectID, scopes)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (ApplicationProjectEditor, error) {
		var editor ApplicationProjectEditor
		err := row.Scan(&editor.ID, &editor.Name, &editor.AutomationAssign)
		return editor, err
	})
}
