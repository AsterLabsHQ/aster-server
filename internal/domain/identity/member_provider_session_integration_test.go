package identity_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"strings"
	"testing"
	"time"

	domainidentity "ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
)

func TestMemberProviderSessionLogoutOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := domainidentity.NewService(platformdb.NewTxManager(db))
	const issuer, subject = "https://issuer.example.test/member-logout", "shared-subject"
	const otherIssuer, otherTenant = "https://other-issuer.example.test/member-logout", "provider-logout-tenant"
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ($1, 'Other login tenant')`, otherTenant)
	mustIdentity(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id)
		SELECT $1, $2, user_id FROM tenant_members WHERE (tenant_id,id)=($3,$4)`, otherTenant, "shared-member", actor.TenantID, actor.MemberID)
	mustIdentity(t, err)
	mustIdentity(t, identities.BindMemberOIDC(ctx, actor.TenantID, actor.MemberID, issuer, subject))
	mustIdentity(t, identities.BindMemberOIDC(ctx, actor.TenantID, actor.MemberID, otherIssuer, subject))

	create := func(tenant, issuing string, provider domainidentity.MemberSessionProvider) domainidentity.MemberSessionCredential {
		credential, err := identities.CreateMemberSession(ctx, tenant, issuing, subject, provider)
		mustIdentity(t, err)
		return credential
	}
	provider := domainidentity.MemberSessionProvider{ClientID: "ones-client", SessionID: "opaque-provider-session"}
	primary := create(actor.TenantID, issuer, provider)
	crossTenant := create(otherTenant, issuer, provider)
	newSID := create(actor.TenantID, issuer, domainidentity.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "fresh-sid"})
	newClient := create(actor.TenantID, issuer, domainidentity.MemberSessionProvider{ClientID: "other-client", SessionID: provider.SessionID})
	newIssuer := create(actor.TenantID, otherIssuer, provider)
	noSID := create(actor.TenantID, issuer, domainidentity.MemberSessionProvider{ClientID: provider.ClientID})
	sessionDigest := sha256.Sum256([]byte(primary.Token))
	var rowJSON string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT to_jsonb(member_sessions)::text FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&rowJSON))
	if strings.Contains(rowJSON, provider.SessionID) || strings.Contains(rowJSON, primary.Token) {
		t.Fatal("local session retained a raw provider SID or cookie")
	}

	mustIdentity(t, identities.RevokeMemberProviderSession(ctx, issuer, provider, "unmatched-subject"))
	_, err = identities.ResolveMemberSession(ctx, primary.Token)
	mustIdentity(t, err)
	anotherLocal := create(actor.TenantID, issuer, provider)
	mustIdentity(t, identities.RevokeMemberProviderSession(ctx, issuer, provider, subject))
	for _, credential := range []domainidentity.MemberSessionCredential{primary, crossTenant, anotherLocal} {
		_, err = identities.ResolveMemberSession(ctx, credential.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	}
	for _, credential := range []domainidentity.MemberSessionCredential{newSID, newClient, newIssuer, noSID} {
		_, err = identities.ResolveMemberSession(ctx, credential.Token)
		mustIdentity(t, err)
	}
	var revokedAt time.Time
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT revoked_at FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&revokedAt))
	mustIdentity(t, identities.RevokeMemberProviderSession(ctx, issuer, provider, subject))
	var repeatedAt time.Time
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT revoked_at FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&repeatedAt))
	if !repeatedAt.Equal(revokedAt) {
		t.Fatal("replayed logout changed the original revocation time")
	}
	_, err = identities.CreateMemberSession(ctx, otherTenant, issuer, subject, provider)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_login")

	t.Run("callback first and logout revokes the newly committed session", func(t *testing.T) {
		provider := domainidentity.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "sid-created-before-logout"}
		blocker, err := db.BeginTx(ctx, nil)
		mustIdentity(t, err)
		defer blocker.Rollback()
		var blockerPID int
		mustIdentity(t, blocker.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM tenant_members
			WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, actor.TenantID, actor.MemberID).Scan(&blockerPID))

		var credential domainidentity.MemberSessionCredential
		callback := make(chan error, 1)
		go func() {
			var err error
			credential, err = identities.CreateMemberSession(ctx, actor.TenantID, issuer, subject, provider)
			callback <- err
		}()
		callbackPID := waitForProviderSessionBlocker(t, ctx, db, blockerPID, callback)
		logout := make(chan error, 1)
		go func() {
			logout <- identities.RevokeMemberProviderSession(ctx, issuer, provider, subject)
		}()
		waitForProviderSessionBlocker(t, ctx, db, callbackPID, logout)
		mustIdentity(t, blocker.Commit())
		select {
		case err := <-callback:
			mustIdentity(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case err := <-logout:
			mustIdentity(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		_, err = identities.ResolveMemberSession(ctx, credential.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	})

	t.Run("logout first and callback waits for committed cancellation", func(t *testing.T) {
		provider := domainidentity.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "sid-before-first-local-session"}
		blocker, err := db.BeginTx(ctx, nil)
		mustIdentity(t, err)
		defer blocker.Rollback()
		_, err = blocker.ExecContext(ctx, `LOCK TABLE member_oidc_session_revocations IN SHARE MODE`)
		mustIdentity(t, err)
		var blockerPID int
		mustIdentity(t, blocker.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID))

		logout := make(chan error, 1)
		go func() { logout <- identities.RevokeMemberProviderSession(ctx, issuer, provider, "") }()
		logoutPID := waitForProviderSessionBlocker(t, ctx, db, blockerPID, logout)
		callback := make(chan error, 1)
		go func() {
			_, err := identities.CreateMemberSession(ctx, otherTenant, issuer, subject, provider)
			callback <- err
		}()
		waitForProviderSessionBlocker(t, ctx, db, logoutPID, callback)
		mustIdentity(t, blocker.Commit())
		select {
		case err := <-logout:
			mustIdentity(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case err := <-callback:
			requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_login")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	})
}
