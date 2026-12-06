package identity_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
)

func TestOIDCProviderSessionLogoutOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	repo := identity.NewService(platformdb.NewTxManager(db))
	const issuer, subject = "https://issuer.example.test/member-logout", "shared-subject"
	const otherIssuer, otherTenant = "https://other-issuer.example.test/member-logout", "provider-logout-tenant"
	const tenantID, memberID = "provider-login-tenant", "provider-login-member"
	seedIdentityTenant(t, ctx, db, tenantID)
	seedIdentityMember(t, ctx, db, tenantID, memberID, false)
	seedIdentityTenant(t, ctx, db, otherTenant)
	_, err := db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id)
		SELECT $1, $2, user_id FROM tenant_members WHERE (tenant_id,id)=($3,$4)`, otherTenant, "shared-member", tenantID, memberID)
	mustIdentity(t, err)
	mustIdentity(t, repo.BindMemberOIDC(ctx, tenantID, memberID, issuer, subject))
	mustIdentity(t, repo.BindMemberOIDC(ctx, tenantID, memberID, otherIssuer, subject))

	create := func(tenant, issuing string, provider identity.MemberSessionProvider) identity.MemberSessionCredential {
		credential, err := repo.CreateMemberSession(ctx, tenant, issuing, subject, provider)
		mustIdentity(t, err)
		return credential
	}
	provider := identity.MemberSessionProvider{ClientID: "ones-client", SessionID: "opaque-provider-session"}
	primary := create(tenantID, issuer, provider)
	crossTenant := create(otherTenant, issuer, provider)
	newSID := create(tenantID, issuer, identity.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "fresh-sid"})
	newClient := create(tenantID, issuer, identity.MemberSessionProvider{ClientID: "other-client", SessionID: provider.SessionID})
	newIssuer := create(tenantID, otherIssuer, provider)
	noSID := create(tenantID, issuer, identity.MemberSessionProvider{ClientID: provider.ClientID})
	sessionDigest := sha256.Sum256([]byte(primary.Token))
	var rowJSON string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT to_jsonb(member_sessions)::text FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&rowJSON))
	if strings.Contains(rowJSON, provider.SessionID) || strings.Contains(rowJSON, primary.Token) {
		t.Fatal("local session retained a raw provider SID or cookie")
	}

	mustIdentity(t, repo.RevokeMemberProviderSession(ctx, issuer, provider, "unmatched-subject"))
	_, err = repo.ResolveMemberSession(ctx, primary.Token)
	mustIdentity(t, err)
	anotherLocal := create(tenantID, issuer, provider)
	mustIdentity(t, repo.RevokeMemberProviderSession(ctx, issuer, provider, subject))
	for _, credential := range []identity.MemberSessionCredential{primary, crossTenant, anotherLocal} {
		_, err = repo.ResolveMemberSession(ctx, credential.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	}
	for _, credential := range []identity.MemberSessionCredential{newSID, newClient, newIssuer, noSID} {
		_, err = repo.ResolveMemberSession(ctx, credential.Token)
		mustIdentity(t, err)
	}
	var revokedAt time.Time
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT revoked_at FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&revokedAt))
	mustIdentity(t, repo.RevokeMemberProviderSession(ctx, issuer, provider, subject))
	var repeatedAt time.Time
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT revoked_at FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&repeatedAt))
	if !repeatedAt.Equal(revokedAt) {
		t.Fatal("replayed logout changed the original revocation time")
	}
	_, err = repo.CreateMemberSession(ctx, otherTenant, issuer, subject, provider)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_login")

	t.Run("callback first and logout revokes the newly committed session", func(t *testing.T) {
		provider := identity.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "sid-created-before-logout"}
		blocker, err := db.BeginTx(ctx, nil)
		mustIdentity(t, err)
		defer blocker.Rollback()
		var blockerPID int
		mustIdentity(t, blocker.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM tenant_members
			WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, tenantID, memberID).Scan(&blockerPID))

		var credential identity.MemberSessionCredential
		callback := make(chan error, 1)
		go func() {
			var err error
			credential, err = repo.CreateMemberSession(ctx, tenantID, issuer, subject, provider)
			callback <- err
		}()
		callbackPID := waitForProviderSessionBlocker(t, ctx, db, blockerPID, callback)
		logout := make(chan error, 1)
		go func() { logout <- repo.RevokeMemberProviderSession(ctx, issuer, provider, subject) }()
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
		_, err = repo.ResolveMemberSession(ctx, credential.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	})

	t.Run("logout first and callback waits for committed cancellation", func(t *testing.T) {
		provider := identity.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "sid-before-first-local-session"}
		blocker, err := db.BeginTx(ctx, nil)
		mustIdentity(t, err)
		defer blocker.Rollback()
		_, err = blocker.ExecContext(ctx, `LOCK TABLE member_oidc_session_revocations IN SHARE MODE`)
		mustIdentity(t, err)
		var blockerPID int
		mustIdentity(t, blocker.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID))

		logout := make(chan error, 1)
		go func() { logout <- repo.RevokeMemberProviderSession(ctx, issuer, provider, "") }()
		logoutPID := waitForProviderSessionBlocker(t, ctx, db, blockerPID, logout)
		callback := make(chan error, 1)
		go func() {
			_, err := repo.CreateMemberSession(ctx, otherTenant, issuer, subject, provider)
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

func waitForProviderSessionBlocker(t *testing.T, ctx context.Context, db *sql.DB, blockerPID int, result <-chan error) int {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blockedPID int
		mustIdentity(t, db.QueryRowContext(ctx, `SELECT COALESCE((SELECT pid FROM pg_stat_activity
			WHERE $1::integer = ANY(pg_blocking_pids(pid)) LIMIT 1), 0)`, blockerPID).Scan(&blockedPID))
		if blockedPID != 0 {
			return blockedPID
		}
		select {
		case err := <-result:
			t.Fatalf("OIDC operation completed before the other transaction released its lock: %v", err)
		case <-ctx.Done():
			t.Fatalf("OIDC operation did not wait for transaction %d: %v", blockerPID, ctx.Err())
		case <-ticker.C:
		}
	}
}

func TestOIDCLoginStateRequiresBrowserAndIsConsumedOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	service := identity.NewService(platformdb.NewTxManager(db))

	const tenantID = "login-attempt-tenant"
	const issuer = "https://issuer.example.test/login"
	seedIdentityTenant(t, ctx, db, tenantID)

	attempt, err := service.StartMemberLogin(ctx, tenantID, issuer)
	mustIdentity(t, err)
	other, err := service.StartMemberLogin(ctx, tenantID, issuer)
	mustIdentity(t, err)
	_, err = service.ConsumeMemberLogin(ctx, attempt.State, other.BrowserToken)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_login")

	type result struct {
		challenge identity.MemberLoginChallenge
		err       error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			challenge, err := service.ConsumeMemberLogin(ctx, attempt.State, attempt.BrowserToken)
			results <- result{challenge: challenge, err: err}
		}()
	}
	close(start)
	consumed := 0
	for range 2 {
		select {
		case got := <-results:
			if got.err != nil {
				requireIdentityError(t, got.err, http.StatusUnauthorized, "invalid_member_login")
				continue
			}
			consumed++
			if got.challenge.TenantID != tenantID || got.challenge.Issuer != issuer ||
				got.challenge.Nonce != attempt.Nonce || got.challenge.PKCEVerifier != attempt.PKCEVerifier {
				t.Fatal("consumed login challenge did not preserve its original binding")
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if consumed != 1 {
		t.Fatalf("successful login state consumptions = %d, want 1", consumed)
	}
}
