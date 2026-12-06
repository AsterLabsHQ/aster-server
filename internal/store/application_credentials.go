package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

func invalidApplicationToken() error {
	return &Error{Code: "invalid_token", Message: "应用访问令牌无效或已过期", Status: 401}
}

func validApplicationPrincipal(actor Principal) bool {
	return actor.MemberID == "" && actor.TenantID != "" && actor.AppID != "" && actor.InstallationID != "" && actor.appTokenDigest != [32]byte{}
}

type applicationIdentity struct {
	Scopes []string
}

// Legacy project and record authorization rechecks live scopes in the
// caller's transaction while OpenPlatform owns credential mutations.
func liveApplicationIdentityForActor(ctx context.Context, queries interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, actor Principal) (applicationIdentity, error) {
	if !validApplicationPrincipal(actor) {
		return applicationIdentity{}, invalidApplicationToken()
	}
	var rawScopes []byte
	err := queries.QueryRowContext(ctx, `SELECT array_to_json(t.scopes)
		FROM application_access_tokens t
		JOIN application_installations i ON (i.tenant_id, i.id) = (t.tenant_id, t.installation_id)
		JOIN applications a ON a.id = i.application_id
		WHERE t.digest = $1 AND t.expires_at > clock_timestamp() AND i.revoked_at IS NULL
		AND t.credential_revision = i.credential_revision AND t.scopes <@ i.authorized_scopes AND t.scopes <@ a.scopes
		AND i.tenant_id = $2 AND i.id = $3 AND i.application_id = $4`,
		actor.appTokenDigest[:], actor.TenantID, actor.InstallationID, actor.AppID).Scan(&rawScopes)
	if errors.Is(err, sql.ErrNoRows) {
		return applicationIdentity{}, invalidApplicationToken()
	}
	if err != nil {
		return applicationIdentity{}, err
	}
	var identity applicationIdentity
	err = json.Unmarshal(rawScopes, &identity.Scopes)
	return identity, err
}

// Mutating callers must lock the project before asking for the installation lock.
func appInstallationAccess(ctx context.Context, tx *sql.Tx, actor Principal, requiredScope string, lock bool) error {
	if read := metricDigestChartReadFrom(ctx); read != nil {
		return read.requireInstallation(tx, actor, requiredScope, lock)
	}
	if execution := recordImportApplicationExecutionFrom(ctx); execution != nil {
		return execution.requireInstallation(tx, actor, requiredScope, lock)
	}
	if !validApplicationPrincipal(actor) {
		return invalidApplicationToken()
	}
	if lock {
		var locked int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM application_installations
			WHERE tenant_id = $1 AND id = $2 AND application_id = $3 AND revoked_at IS NULL FOR UPDATE`,
			actor.TenantID, actor.InstallationID, actor.AppID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidApplicationToken()
		}
		if err != nil {
			return err
		}
	}
	identity, err := liveApplicationIdentityForActor(ctx, tx, actor)
	if err != nil {
		return err
	}
	return requireApplicationScope(identity.Scopes, requiredScope)
}

func requireApplicationScope(scopes []string, requiredScope string) error {
	if requiredScope != "" && !slices.Contains(scopes, requiredScope) {
		return &Error{Code: "insufficient_scope", Message: "应用访问令牌未获得此权限", Status: 403}
	}
	return nil
}
