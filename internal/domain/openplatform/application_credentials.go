package openplatform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
)

const (
	ApplicationTokenPrefix  = "ones_app_"
	applicationSecretPrefix = "ones_secret_"
	applicationTokenTTL     = 900
)

var configIdentifier = validate.ConfigIdentifierPattern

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

func newOpaqueCredential(prefix string) string {
	var entropy [32]byte
	rand.Read(entropy[:])
	return prefix + base64.RawURLEncoding.EncodeToString(entropy[:])
}

func validOpaqueCredential(credential, prefix string) bool {
	raw, ok := strings.CutPrefix(credential, prefix)
	if !ok || len(raw) != base64.RawURLEncoding.EncodedLen(32) {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	return err == nil && len(decoded) == 32
}

func applicationSecretDigest(installationID string, revision int64, secret string) [sha256.Size]byte {
	// Bind the digest to both the installation and the credential revision.
	return sha256.Sum256([]byte("ones-installation-v1\x00" + installationID + "\x00" + strconv.FormatInt(revision, 10) + "\x00" + secret))
}

func (s *Service) IssueApplicationToken(ctx context.Context, tenantID, clientID, secret string, requestedScopes []string) (ApplicationAccessToken, error) {
	badClient := errs.Unauthorized(errs.CodeInvalidClient, "应用凭据无效")
	if tenantID == "" || !configIdentifier.MatchString(clientID) || !validOpaqueCredential(secret, applicationSecretPrefix) {
		return ApplicationAccessToken{}, badClient
	}
	db := s.tx.DB()
	if db == nil {
		return ApplicationAccessToken{}, platformdb.ErrNilDB
	}
	var revision int64
	var storedDigest []byte
	err := db.QueryRowContext(ctx, `SELECT credential_revision, secret_digest
		FROM application_installations WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL`, tenantID, clientID).Scan(&revision, &storedDigest)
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

	var result ApplicationAccessToken
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Authenticate before locking, then recheck the same credential under the lock.
		var rawAuthorized []byte
		err := tx.QueryRowContext(ctx, `SELECT array_to_json(authorized_scopes) FROM application_installations
			WHERE tenant_id = $1 AND id = $2 AND credential_revision = $3 AND secret_digest = $4 AND revoked_at IS NULL
			FOR UPDATE`, tenantID, clientID, revision, storedDigest).Scan(&rawAuthorized)
		if errors.Is(err, sql.ErrNoRows) {
			return badClient
		}
		if err != nil {
			return err
		}
		var scopes []string
		if err := json.Unmarshal(rawAuthorized, &scopes); err != nil {
			return err
		}
		if len(requestedScopes) > 0 {
			requested, valid := normalizeApplicationScopes(requestedScopes)
			if !valid || !allowsApplicationScopes(scopes, requested) {
				return errs.Invalid("invalid_scope", "申请的权限超出应用安装授权")
			}
			scopes = requested
		}
		token := newOpaqueCredential(ApplicationTokenPrefix)
		digest := sha256.Sum256([]byte(token))
		if _, err := tx.ExecContext(ctx, `DELETE FROM application_access_tokens
			WHERE tenant_id = $1 AND installation_id = $2 AND expires_at <= clock_timestamp()`, tenantID, clientID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO application_access_tokens (tenant_id, installation_id, digest, credential_revision, scopes, expires_at)
			VALUES ($1, $2, $3, $4, $5, clock_timestamp() + $6::integer * interval '1 second')`,
			tenantID, clientID, digest[:], revision, scopes, applicationTokenTTL); err != nil {
			return err
		}
		result = ApplicationAccessToken{AccessToken: token, TokenType: "Bearer", ExpiresIn: applicationTokenTTL, Scope: strings.Join(scopes, " ")}
		return nil
	})
	if err != nil {
		return ApplicationAccessToken{}, err
	}
	return result, nil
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
	return errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

func scanLiveApplicationIdentity(row platformdb.RowScanner) (ApplicationIdentity, error) {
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

func (s *Service) ResolveApplicationToken(ctx context.Context, raw string) (authz.InstallationBearer, error) {
	if !validOpaqueCredential(raw, ApplicationTokenPrefix) {
		return authz.InstallationBearer{}, invalidApplicationToken()
	}
	db := s.tx.DB()
	if db == nil {
		return authz.InstallationBearer{}, platformdb.ErrNilDB
	}
	digest := sha256.Sum256([]byte(raw))
	identity, err := scanLiveApplicationIdentity(db.QueryRowContext(ctx, liveApplicationIdentityQuery, digest[:]))
	if err != nil {
		return authz.InstallationBearer{}, err
	}
	subject, err := authz.NewInstallationSubject(identity.TenantID, identity.ApplicationID, identity.InstallationID)
	if err != nil {
		return authz.InstallationBearer{}, err
	}
	return authz.NewInstallationBearer(subject, digest)
}

func (s *Service) ApplicationIdentity(ctx context.Context, bearer authz.InstallationBearer) (ApplicationIdentity, error) {
	db := s.tx.DB()
	if db == nil {
		return ApplicationIdentity{}, platformdb.ErrNilDB
	}
	return liveApplicationIdentity(ctx, db, bearer)
}

type applicationIdentityQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func liveApplicationIdentity(ctx context.Context, queries applicationIdentityQueryer, bearer authz.InstallationBearer) (ApplicationIdentity, error) {
	subject := bearer.Subject()
	digest := bearer.TokenDigest()
	if subject.Kind() != authz.Installation || digest == [32]byte{} {
		return ApplicationIdentity{}, invalidApplicationToken()
	}
	return scanLiveApplicationIdentity(queries.QueryRowContext(ctx, liveApplicationIdentityQuery+`
		AND i.tenant_id = $2 AND i.id = $3 AND i.application_id = $4`,
		digest[:], subject.TenantID(), subject.InstallationID(), subject.ApplicationID()))
}
