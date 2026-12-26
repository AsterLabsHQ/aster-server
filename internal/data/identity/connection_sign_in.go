package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	connectionStatePrefix   = "ones_sso_state_"
	connectionBrowserPrefix = "ones_sso_browser_"

	connectionSignIn = "sign_in"
	connectionLink   = "link"
	connectionTest   = "test"
)

func invalidConnectionSignIn() error {
	return errs.Unauthorized("invalid_connection_sign_in", "登录请求无效或已过期，请重新登录")
}

func identityProviderFailed(cause error) error {
	return errs.Unauthorized("identity_provider_failed", "登录服务验证失败").WithCause(cause)
}

func connectionCallbackURL(origin, connectionID string) string {
	return origin + "/open/v1/auth/connections/" + connectionID + "/callback"
}

func connectionVerifierScope(state [32]byte) string {
	return "connection_sign_ins\x00" + string(state[:]) + "\x00verifier"
}

// StartConnectionSignIn sends an anonymous browser to an active service.
func (s *Service) StartConnectionSignIn(ctx context.Context, tenantID, connectionID, origin string) (identitybiz.ConnectionStart, error) {
	return s.startConnection(ctx, tenantID, connectionID, origin, connectionSignIn, "")
}

// StartIdentityLink lets a signed-in member add an active service to their membership.
func (s *Service) StartIdentityLink(ctx context.Context, actor authz.Subject, connectionID, origin string) (identitybiz.ConnectionStart, error) {
	if actor.Kind() != authz.Member {
		return identitybiz.ConnectionStart{}, applicationOperationForbidden()
	}
	return s.startConnection(ctx, actor.TenantID(), connectionID, origin, connectionLink, actor.MemberID())
}

// StartConnectionTest lets an owner prove the present configuration before it is used.
func (s *Service) StartConnectionTest(ctx context.Context, actor authz.Subject, sessionToken, connectionID, origin string) (identitybiz.ConnectionStart, error) {
	if err := s.writeSignInSettings(ctx, actor, sessionToken, func(*sql.Tx) error { return nil }); err != nil {
		return identitybiz.ConnectionStart{}, err
	}
	return s.startConnection(ctx, actor.TenantID(), connectionID, origin, connectionTest, actor.MemberID())
}

func (s *Service) startConnection(ctx context.Context, tenantID, rawID, origin, purpose, memberID string) (identitybiz.ConnectionStart, error) {
	if s.secrets == nil || s.oidc == nil {
		return identitybiz.ConnectionStart{}, identityKeyRequired()
	}
	if purpose == connectionSignIn {
		if err := s.requirePlatformMethodAllowed(ctx, identitybiz.SignInMethodSSO); err != nil {
			return identitybiz.ConnectionStart{}, err
		}
	}
	id, err := uuid.Parse(rawID)
	if err != nil {
		return identitybiz.ConnectionStart{}, identityConnectionNotFound()
	}
	app := oidcApplication{redirectURL: connectionCallbackURL(origin, id.String())}
	var revision int64
	err = s.tx.DB().QueryRowContext(ctx, `SELECT issuer,client_id,revision FROM identity_connections
		WHERE (tenant_id,id)=($1,$2) AND (status='active' OR $3)`, tenantID, id, purpose == connectionTest).
		Scan(&app.issuer, &app.clientID, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.ConnectionStart{}, identityConnectionNotFound()
	}
	if err != nil {
		return identitybiz.ConnectionStart{}, err
	}
	result := identitybiz.ConnectionStart{BrowserToken: newOpaqueCredential(connectionBrowserPrefix)}
	state, nonce, verifier := newOpaqueCredential(connectionStatePrefix), newOpaqueCredential(""), oauth2.GenerateVerifier()
	result.URL, err = s.oidc.authorizationURL(ctx, app, state, nonce, verifier)
	if err != nil {
		return identitybiz.ConnectionStart{}, errs.Conflict("identity_provider_unavailable", "无法连接登录服务，请稍后重试或检查签发者").WithCause(err)
	}
	stateDigest, browser := sha256.Sum256([]byte(state)), sha256.Sum256([]byte(result.BrowserToken))
	sealed, err := s.secrets.seal(connectionVerifierScope(stateDigest), verifier)
	if err != nil {
		return identitybiz.ConnectionStart{}, err
	}
	err = s.tx.DB().QueryRowContext(ctx, `INSERT INTO connection_sign_ins
		(state_digest,browser_digest,tenant_id,connection_id,connection_revision,purpose,member_id,nonce,verifier_sealed,expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,statement_timestamp()+interval '10 minutes') RETURNING expires_at`,
		stateDigest[:], browser[:], tenantID, id, revision, purpose, memberID, nonce, sealed).Scan(&result.ExpiresAt)
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, err
}

type pendingConnection struct {
	app                              oidcApplication
	id                               uuid.UUID
	revision                         int64
	tenantID, purpose, member, nonce string
	verifier, requestID              string
}

// takeConnectionSignIn uses the state once, also when the rest fails.
func (s *Service) takeConnectionSignIn(ctx context.Context, tenantID, rawID, origin string, input identitybiz.ConnectionReturn) (pendingConnection, error) {
	if s.secrets == nil || s.oidc == nil {
		return pendingConnection{}, identityKeyRequired()
	}
	id, err := uuid.Parse(rawID)
	if err != nil || tenantID == "" || !validOpaqueCredential(input.State, connectionStatePrefix) ||
		!validOpaqueCredential(input.BrowserToken, connectionBrowserPrefix) {
		return pendingConnection{}, invalidConnectionSignIn()
	}
	pending := pendingConnection{tenantID: tenantID, id: id, app: oidcApplication{redirectURL: connectionCallbackURL(origin, id.String())}}
	state, browser := sha256.Sum256([]byte(input.State)), sha256.Sum256([]byte(input.BrowserToken))
	var secret, verifier []byte
	err = s.tx.DB().QueryRowContext(ctx, `DELETE FROM connection_sign_ins sign USING identity_connections c
		WHERE (sign.state_digest,sign.browser_digest,sign.tenant_id,sign.connection_id)=($1,$2,$3,$4) AND sign.expires_at>statement_timestamp()
		AND (c.tenant_id,c.id,c.revision)=(sign.tenant_id,sign.connection_id,sign.connection_revision)
		AND (c.status='active' OR sign.purpose='test')
		RETURNING c.issuer,c.client_id,c.secret_sealed,c.revision,sign.purpose,COALESCE(sign.member_id,''),sign.nonce,sign.verifier_sealed`,
		state[:], browser[:], tenantID, id).
		Scan(&pending.app.issuer, &pending.app.clientID, &secret, &pending.revision, &pending.purpose, &pending.member, &pending.nonce, &verifier)
	if errors.Is(err, sql.ErrNoRows) {
		return pendingConnection{}, invalidConnectionSignIn()
	}
	if err != nil {
		return pendingConnection{}, err
	}
	if secret != nil {
		if pending.app.secret, err = s.secrets.open(connectionSecretScope(tenantID, id.String()), secret); err != nil {
			return pendingConnection{}, err
		}
	}
	pending.verifier, err = s.secrets.open(connectionVerifierScope(state), verifier)
	return pending, err
}

// CompleteConnection ends a redirect. It signs a person in, links the service
// to a member, or records a successful test.
func (s *Service) CompleteConnection(ctx context.Context, tenantID, connectionID, origin, requestID string, input identitybiz.ConnectionReturn) (identitybiz.ConnectionOutcome, error) {
	pending, err := s.takeConnectionSignIn(ctx, tenantID, connectionID, origin, input)
	if err != nil {
		return identitybiz.ConnectionOutcome{}, err
	}
	pending.requestID = requestID
	outcome := identitybiz.ConnectionOutcome{Purpose: pending.purpose}
	var person externalIdentity
	if input.Error != "" || input.Code == "" {
		err = errors.New("the sign-in service returned no code: " + input.Error)
	} else {
		person, err = s.oidc.exchange(ctx, pending.app, input.Code, pending.nonce, pending.verifier)
	}
	if err != nil {
		// Owners need the reason to correct the configuration.
		reason := []rune(err.Error())
		auditErr := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			return appendIdentityAudit(ctx, tx, tenantID, pending.member, requestID, "connection_failed", &pending.id,
				map[string]any{"purpose": pending.purpose, "reason": string(reason[:min(len(reason), 300)])})
		})
		return outcome, errors.Join(identityProviderFailed(err), auditErr)
	}
	switch pending.purpose {
	case connectionTest:
		return outcome, s.recordConnectionTest(ctx, pending)
	case connectionLink:
		return outcome, s.linkIdentity(ctx, pending, person)
	default:
		session, err := s.signInWithIdentity(ctx, pending, person)
		if err == nil {
			outcome.Session = &session
		}
		return outcome, err
	}
}

func (s *Service) recordConnectionTest(ctx context.Context, pending pendingConnection) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, pending.tenantID, true); err != nil {
			return err
		}
		if err := requireTenantOwnerID(ctx, tx, pending.tenantID, pending.member); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE identity_connections SET tested_revision=revision
			WHERE (tenant_id,id,revision)=($1,$2,$3)`, pending.tenantID, pending.id, pending.revision)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			return errors.Join(err, staleIdentityConnection())
		}
		return appendIdentityAudit(ctx, tx, pending.tenantID, pending.member, pending.requestID, "connection_tested", &pending.id, nil)
	})
}

func requireTenantOwnerID(ctx context.Context, tx *sql.Tx, tenantID, memberID string) error {
	owner, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		return err
	}
	return requireTenantOwner(ctx, tx, owner)
}

// requireActiveConnection keeps the service from being disabled until the caller commits.
func requireActiveConnection(ctx context.Context, tx *sql.Tx, pending pendingConnection) error {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT status='active' FROM identity_connections WHERE (tenant_id,id)=($1,$2) FOR SHARE`,
		pending.tenantID, pending.id).Scan(&active)
	if err == nil && !active || errors.Is(err, sql.ErrNoRows) {
		return invalidConnectionSignIn()
	}
	return err
}

func (s *Service) linkIdentity(ctx context.Context, pending pendingConnection, person externalIdentity) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, pending.tenantID, true); err != nil {
			return err
		}
		member, err := authz.NewMemberSubject(pending.tenantID, pending.member)
		if err != nil {
			return err
		}
		if err := requireTenantMember(ctx, tx, member); err != nil {
			return err
		}
		if err := requireActiveConnection(ctx, tx, pending); err != nil {
			return err
		}
		var same bool
		err = tx.QueryRowContext(ctx, `SELECT bool_and(subject=$3 AND member_id=$4) FROM external_identities
			WHERE tenant_id=$1 AND connection_id=$2 AND (subject=$3 OR member_id=$4) HAVING count(*)>0`,
			pending.tenantID, pending.id, person.subject, pending.member).Scan(&same)
		if err == nil && same {
			return nil
		}
		if err == nil {
			return conflict("identity_already_linked", "此登录身份或成员已有其他关联")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return insertExternalIdentity(ctx, tx, pending, person.subject, pending.member)
	})
}

func insertExternalIdentity(ctx context.Context, tx *sql.Tx, pending pendingConnection, subject, memberID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO external_identities (tenant_id,connection_id,subject,member_id) VALUES ($1,$2,$3,$4)`,
		pending.tenantID, pending.id, subject, memberID); err != nil {
		return err
	}
	return appendIdentityAudit(ctx, tx, pending.tenantID, memberID, pending.requestID, "identity_linked", &pending.id, nil)
}

func (s *Service) signInWithIdentity(ctx context.Context, pending pendingConnection, person externalIdentity) (identitybiz.MemberSessionCredential, error) {
	var known bool
	if err := s.tx.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM external_identities WHERE (tenant_id,connection_id,subject)=($1,$2,$3))`,
		pending.tenantID, pending.id, person.subject).Scan(&known); err != nil {
		return identitybiz.MemberSessionCredential{}, err
	}
	var session identitybiz.MemberSessionCredential
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Only a new member changes the directory.
		if err := lockTenantDirectory(ctx, tx, pending.tenantID, !known); err != nil {
			return err
		}
		if err := requireActiveConnection(ctx, tx, pending); err != nil {
			return err
		}
		var userID uuid.UUID
		err := tx.QueryRowContext(ctx, `SELECT m.user_id FROM external_identities e JOIN tenant_members m ON (m.tenant_id,m.id)=(e.tenant_id,e.member_id)
			WHERE (e.tenant_id,e.connection_id,e.subject)=($1,$2,$3)`, pending.tenantID, pending.id, person.subject).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			if known {
				return invalidConnectionSignIn()
			}
			var linked bool
			userID, linked, err = autoLinkManagedIdentity(ctx, tx, pending, person)
			if err == nil && !linked {
				userID, err = provisionIdentityMember(ctx, tx, pending, person)
			}
		}
		if err != nil {
			return err
		}
		memberID, err := lockMemberForAccount(ctx, tx, pending.tenantID, userID)
		if err != nil {
			return err
		}
		if memberID == "" {
			return memberIdentityNotBound()
		}
		if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
			return err
		}
		if err := requirePlatformMethodAllowedTx(ctx, tx, identitybiz.SignInMethodSSO); err != nil {
			return err
		}
		session, err = issueMemberSession(ctx, tx, pending.tenantID, memberID, userID, "oidc", &memberSessionOrigin{connectionID: &pending.id})
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE external_identities SET last_login_at=GREATEST(last_login_at,statement_timestamp())
			WHERE (tenant_id,connection_id,subject)=($1,$2,$3)`, pending.tenantID, pending.id, person.subject)
		return err
	})
	return session, err
}

// autoLinkManagedIdentity links a managed member of this organization when OIDC
// delivers a verified email in a verified organization domain. Personal accounts
// are never auto-linked.
func autoLinkManagedIdentity(ctx context.Context, tx *sql.Tx, pending pendingConnection, person externalIdentity) (uuid.UUID, bool, error) {
	if !person.emailVerified {
		return uuid.Nil, false, nil
	}
	email, ok := identitybiz.NormalizeContact("email", person.email)
	if !ok {
		return uuid.Nil, false, nil
	}
	_, domain, ok := strings.Cut(email, "@")
	if !ok || domain == "" {
		return uuid.Nil, false, nil
	}
	var verifiedDomain bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tenant_domains WHERE (tenant_id,domain)=($1,$2) AND verified_at IS NOT NULL
	)`, pending.tenantID, domain).Scan(&verifiedDomain); err != nil {
		return uuid.Nil, false, err
	}
	if !verifiedDomain {
		return uuid.Nil, false, nil
	}
	type candidate struct {
		memberID string
		userID   uuid.UUID
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.id,m.user_id FROM tenant_members m
		JOIN users u ON u.id=m.user_id
		WHERE m.tenant_id=$1 AND m.kind='human' AND u.managed_by_tenant_id=$1
			AND lower(m.work_email)=$2
			AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status='active'
			AND NOT EXISTS (
				SELECT 1 FROM external_identities e
				WHERE (e.tenant_id,e.connection_id,e.member_id)=(m.tenant_id,$3,m.id)
			)
		LIMIT 2`, pending.tenantID, email, pending.id)
	if err != nil {
		return uuid.Nil, false, err
	}
	matches, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (candidate, error) {
		var item candidate
		err := row.Scan(&item.memberID, &item.userID)
		return item, err
	})
	if err != nil || len(matches) != 1 {
		return uuid.Nil, false, err
	}
	if err := insertExternalIdentity(ctx, tx, pending, person.subject, matches[0].memberID); err != nil {
		return uuid.Nil, false, err
	}
	return matches[0].userID, true, nil
}

// provisionIdentityMember creates a member for a person who is new to the
// organization. An address that a member already uses is never enough to become
// that member: they sign in and link the service themselves.
func provisionIdentityMember(ctx context.Context, tx *sql.Tx, pending pendingConnection, person externalIdentity) (uuid.UUID, error) {
	policy, err := loadSignInPolicy(ctx, tx, pending.tenantID)
	if err != nil {
		return uuid.UUID{}, err
	}
	if policy.JoinMode != identitybiz.JoinSSO {
		return uuid.UUID{}, errs.Forbidden("identity_not_linked", "此登录身份还没有关联成员，请联系组织管理员")
	}
	email, validEmail := identitybiz.NormalizeContact("email", person.email)
	if validEmail {
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_members m WHERE m.tenant_id=$1 AND m.kind='human'
			AND (lower(m.work_email)=$2 OR EXISTS (SELECT 1 FROM account_contacts c WHERE c.user_id=m.user_id AND (c.kind,c.normalized_value)=('email',$2))))`,
			pending.tenantID, email).Scan(&taken); err != nil {
			return uuid.UUID{}, err
		}
		if taken {
			return uuid.UUID{}, errs.Forbidden("identity_link_required", "已有成员使用此邮箱，请先用原方式登录，再关联登录服务")
		}
	}
	userID, err := platformid.NewUUIDv7()
	if err != nil {
		return uuid.UUID{}, err
	}
	memberID, err := platformid.NewString()
	if err != nil {
		return uuid.UUID{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users (id,name,creation_source,created_by_tenant_id,managed_by_tenant_id)
		VALUES ($1,$2,'sso',$3,$3)`, userID, person.name, pending.tenantID); err != nil {
		return uuid.UUID{}, err
	}
	if !validEmail || !person.emailVerified {
		email = ""
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,user_id,work_email) VALUES ($1,$2,$3,NULLIF($4,''))`,
		pending.tenantID, memberID, userID, email); err != nil {
		return uuid.UUID{}, err
	}
	self, err := authz.NewMemberSubject(pending.tenantID, memberID)
	if err != nil {
		return uuid.UUID{}, err
	}
	member, err := loadTenantDirectoryMember(ctx, tx, pending.tenantID, memberID)
	if err != nil {
		return uuid.UUID{}, err
	}
	if err := appendTenantMemberAudit(ctx, tx, self, pending.requestID, member, "provisioned", []string{"status"}); err != nil {
		return uuid.UUID{}, err
	}
	return userID, insertExternalIdentity(ctx, tx, pending, person.subject, memberID)
}

func (s *Service) IdentityLinks(ctx context.Context, actor authz.Subject) ([]identitybiz.IdentityLink, error) {
	if actor.Kind() != authz.Member {
		return nil, applicationOperationForbidden()
	}
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT c.id::text,c.name,e.linked_at FROM external_identities e
		JOIN identity_connections c ON (c.tenant_id,c.id)=(e.tenant_id,e.connection_id)
		WHERE (e.tenant_id,e.member_id)=($1,$2) ORDER BY e.linked_at,c.id`, actor.TenantID(), actor.MemberID())
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (identitybiz.IdentityLink, error) {
		var link identitybiz.IdentityLink
		err := row.Scan(&link.ConnectionID, &link.ConnectionName, &link.LinkedAt)
		link.LinkedAt = link.LinkedAt.UTC()
		return link, err
	})
}

// RemoveIdentityLink needs a password as another way in. It ends the sessions
// that the service opened.
func (s *Service) RemoveIdentityLink(ctx context.Context, actor authz.Subject, requestID, rawID string) error {
	if actor.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	notFound := errs.Concealed("identity_link_not_found", "没有关联此登录服务")
	id, err := uuid.Parse(rawID)
	if err != nil {
		return notFound
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), true); err != nil {
			return err
		}
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return err
		}
		var password bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_members m JOIN account_passwords p ON p.user_id=m.user_id
			WHERE (m.tenant_id,m.id)=(e.tenant_id,e.member_id) AND p.password_hash IS NOT NULL)
			FROM external_identities e WHERE (e.tenant_id,e.connection_id,e.member_id)=($1,$2,$3)`,
			actor.TenantID(), id, actor.MemberID()).Scan(&password)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound
		}
		if err != nil {
			return err
		}
		if !password {
			return conflict("last_sign_in_method", "这是你唯一的登录方式，请先设置密码")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM external_identities WHERE (tenant_id,connection_id,member_id)=($1,$2,$3)`,
			actor.TenantID(), id, actor.MemberID()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE member_sessions SET revoked_at=GREATEST(clock_timestamp(),created_at)
			WHERE (tenant_id,member_id)=($1,$2) AND connection_id=$3 AND revoked_at IS NULL`, actor.TenantID(), actor.MemberID(), id); err != nil {
			return err
		}
		return appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "identity_unlinked", &id, nil)
	})
}
