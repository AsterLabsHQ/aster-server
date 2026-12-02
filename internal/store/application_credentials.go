package store

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

const (
	ApplicationTokenPrefix  = "ones_app_"
	applicationSecretPrefix = "ones_secret_"
	applicationTokenTTL     = 900
)

type ApplicationAccessToken struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
	Scope       string `json:"scope"`
}

type ApplicationIdentity struct {
	Kind           string   `json:"kind"`
	ApplicationID  string   `json:"applicationId"`
	InstallationID string   `json:"installationId"`
	TenantID       string   `json:"tenantId"`
	Name           string   `json:"name"`
	Scopes         []string `json:"scopes"`
}

func applicationSecretDigest(installationID string, revision int64, secret string) [sha256.Size]byte {
	// The secret already contains 256 random bits. Bind its digest to one installation and revision.
	return sha256.Sum256([]byte("ones-installation-v1\x00" + installationID + "\x00" + strconv.FormatInt(revision, 10) + "\x00" + secret))
}

func (s *Store) IssueApplicationToken(ctx context.Context, clientID, secret string, requestedScopes []string) (ApplicationAccessToken, error) {
	badClient := &Error{Code: "invalid_client", Message: "应用凭据无效", Status: 401}
	if !configIdentifier.MatchString(clientID) || !validOpaqueCredential(secret, applicationSecretPrefix) {
		return ApplicationAccessToken{}, badClient
	}
	var tenantID string
	var revision int64
	var storedDigest []byte
	err := s.db.QueryRowContext(ctx, `SELECT tenant_id, credential_revision, secret_digest
		FROM application_installations WHERE id = $1 AND revoked_at IS NULL`, clientID).Scan(&tenantID, &revision, &storedDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return ApplicationAccessToken{}, badClient
	}
	if err != nil {
		return ApplicationAccessToken{}, err
	}
	givenDigest := applicationSecretDigest(clientID, revision, secret)
	if subtle.ConstantTimeCompare(givenDigest[:], storedDigest) != 1 {
		return ApplicationAccessToken{}, badClient
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ApplicationAccessToken{}, err
	}
	defer tx.Rollback()
	// Authenticate before taking the installation lock, then check the same credential under the lock.
	var rawAuthorized []byte
	err = tx.QueryRowContext(ctx, `SELECT array_to_json(authorized_scopes) FROM application_installations
		WHERE tenant_id = $1 AND id = $2 AND credential_revision = $3 AND secret_digest = $4 AND revoked_at IS NULL
		FOR UPDATE`, tenantID, clientID, revision, storedDigest).Scan(&rawAuthorized)
	if errors.Is(err, sql.ErrNoRows) {
		return ApplicationAccessToken{}, badClient
	}
	if err != nil {
		return ApplicationAccessToken{}, err
	}
	var authorizedScopes []string
	if err := json.Unmarshal(rawAuthorized, &authorizedScopes); err != nil {
		return ApplicationAccessToken{}, err
	}
	scopes := authorizedScopes
	if len(requestedScopes) > 0 {
		var valid bool
		scopes, valid = normalizeApplicationScopes(requestedScopes)
		if !valid || !allowsApplicationScopes(authorizedScopes, scopes) {
			return ApplicationAccessToken{}, invalid("invalid_scope", "申请的权限超出应用安装授权")
		}
	}
	token := newOpaqueCredential(ApplicationTokenPrefix)
	digest := sha256.Sum256([]byte(token))
	if _, err := tx.ExecContext(ctx, `DELETE FROM application_access_tokens
		WHERE tenant_id = $1 AND installation_id = $2 AND expires_at <= clock_timestamp()`, tenantID, clientID); err != nil {
		return ApplicationAccessToken{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO application_access_tokens (tenant_id, installation_id, digest, credential_revision, scopes, expires_at)
		VALUES ($1, $2, $3, $4, $5, clock_timestamp() + $6::integer * interval '1 second')`,
		tenantID, clientID, digest[:], revision, scopes, applicationTokenTTL); err != nil {
		return ApplicationAccessToken{}, err
	}
	if err := tx.Commit(); err != nil {
		return ApplicationAccessToken{}, err
	}
	return ApplicationAccessToken{AccessToken: token, TokenType: "Bearer", ExpiresIn: applicationTokenTTL, Scope: strings.Join(scopes, " ")}, nil
}

func deleteApplicationTokens(ctx context.Context, tx *sql.Tx, tenantID, installationID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM application_access_tokens WHERE tenant_id = $1 AND installation_id = $2`, tenantID, installationID)
	return err
}

const liveApplicationIdentityQuery = `SELECT i.tenant_id, i.application_id, i.id, a.name, array_to_json(t.scopes)
	FROM application_access_tokens t
	JOIN application_installations i ON (i.tenant_id, i.id) = (t.tenant_id, t.installation_id)
	JOIN applications a ON a.id = i.application_id
	WHERE t.digest = $1 AND t.expires_at > clock_timestamp() AND i.revoked_at IS NULL
	AND t.credential_revision = i.credential_revision AND t.scopes <@ i.authorized_scopes AND t.scopes <@ a.scopes`

func invalidApplicationToken() error {
	return &Error{Code: "invalid_token", Message: "应用访问令牌无效或已过期", Status: 401}
}

func scanLiveApplicationIdentity(row scanner) (ApplicationIdentity, error) {
	identity := ApplicationIdentity{Kind: "application"}
	var scopes []byte
	err := row.Scan(&identity.TenantID, &identity.ApplicationID, &identity.InstallationID, &identity.Name, &scopes)
	if errors.Is(err, sql.ErrNoRows) {
		return ApplicationIdentity{}, invalidApplicationToken()
	}
	if err != nil {
		return ApplicationIdentity{}, err
	}
	err = json.Unmarshal(scopes, &identity.Scopes)
	return identity, err
}

func (s *Store) ResolveApplicationToken(ctx context.Context, raw string) (Principal, error) {
	if !validOpaqueCredential(raw, ApplicationTokenPrefix) {
		return Principal{}, invalidApplicationToken()
	}
	digest := sha256.Sum256([]byte(raw))
	identity, err := scanLiveApplicationIdentity(s.db.QueryRowContext(ctx, liveApplicationIdentityQuery, digest[:]))
	if err != nil {
		return Principal{}, err
	}
	return Principal{TenantID: identity.TenantID, AppID: identity.ApplicationID, InstallationID: identity.InstallationID, appTokenDigest: digest}, nil
}

func validApplicationPrincipal(actor Principal) bool {
	return actor.MemberID == "" && actor.TenantID != "" && actor.AppID != "" && actor.InstallationID != "" && actor.appTokenDigest != [32]byte{}
}

const liveApplicationActorCondition = ` AND i.tenant_id = $2 AND i.id = $3 AND i.application_id = $4`

func (s *Store) ApplicationIdentity(ctx context.Context, actor Principal) (ApplicationIdentity, error) {
	return liveApplicationIdentityForActor(ctx, s.db, actor)
}

func liveApplicationIdentityForActor(ctx context.Context, queries interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, actor Principal) (ApplicationIdentity, error) {
	if !validApplicationPrincipal(actor) {
		return ApplicationIdentity{}, invalidApplicationToken()
	}
	return scanLiveApplicationIdentity(queries.QueryRowContext(ctx, liveApplicationIdentityQuery+liveApplicationActorCondition,
		actor.appTokenDigest[:], actor.TenantID, actor.InstallationID, actor.AppID))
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
