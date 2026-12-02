package store

import (
	"context"
	"database/sql"
	"errors"
)

type automationPrincipal struct {
	tx                 *sql.Tx
	projectID          string
	projectRevision    int64
	authorizationID    int64
	installationLocked bool
	runID              string
	transition         *automationTransitionAuthority
}

type automationGrant struct {
	appID           string
	authorizationID int64
	projectRevision int64
}

const automationGrantFrom = ` FROM projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
	JOIN application_installations i ON (i.tenant_id, i.id) = (g.tenant_id, g.installation_id)
	WHERE p.tenant_id = $1 AND p.id = $2 AND i.revoked_at IS NULL AND g.role = 'editor'
	AND $3::text[] <@ i.authorized_scopes`

var automationExecutorScopes = []string{ApplicationScopeEventsRead, ApplicationScopeWorkItemsRead, ApplicationScopeWorkItemsWrite}

func automationAuthorityUnavailable() error {
	return &Error{Code: "automation_authority_unavailable", Message: "自动化所需的应用安装及项目授权已失效或不可用", Status: 403}
}

// Callers that request an installation lock already hold the project lock.
func loadAutomationPrincipal(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string,
	authorizationID int64, runID string, lockInstallation bool) (Principal, error) {
	grant, err := readAutomationGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, lockInstallation)
	if err != nil {
		return Principal{}, err
	}
	return Principal{
		TenantID: tenantID, AppID: grant.appID, InstallationID: installationID,
		automation: &automationPrincipal{tx: tx, projectID: projectID, projectRevision: grant.projectRevision,
			authorizationID: grant.authorizationID, installationLocked: lockInstallation, runID: runID},
	}, nil
}

func readAutomationGrant(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64, lockInstallation bool) (automationGrant, error) {
	query := `SELECT i.application_id, g.authorization_id, COALESCE(p.current_config_revision, 0)` + automationGrantFrom +
		` AND i.id = $4 AND ($5::bigint = 0 OR g.authorization_id = $5)`
	if lockInstallation {
		query += ` FOR UPDATE OF i`
	}
	var grant automationGrant
	err := tx.QueryRowContext(ctx, query, tenantID, projectID, automationExecutorScopes, installationID, authorizationID).
		Scan(&grant.appID, &grant.authorizationID, &grant.projectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return automationGrant{}, automationAuthorityUnavailable()
	}
	return grant, err
}

func automationProjectRevision(ctx context.Context, tx *sql.Tx, actor Principal, projectID, scope string) (int64, error) {
	identity := actor.automation
	if identity == nil || identity.tx != tx || identity.projectID != projectID || identity.authorizationID < 1 ||
		actor.MemberID != "" || actor.appTokenDigest != [32]byte{} ||
		(scope != "" && scope != ApplicationScopeWorkItemsRead && scope != ApplicationScopeWorkItemsWrite) {
		return 0, automationAuthorityUnavailable()
	}
	grant, err := readAutomationGrant(ctx, tx, actor.TenantID, projectID, actor.InstallationID, identity.authorizationID, false)
	if err == nil && grant.appID != actor.AppID {
		return 0, automationAuthorityUnavailable()
	}
	return grant.projectRevision, err
}
