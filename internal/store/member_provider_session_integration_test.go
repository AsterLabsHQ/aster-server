package store_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

func TestMemberProviderSessionLogoutOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	const issuer, subject = "https://issuer.example.test/member-logout", "shared-subject"
	const otherIssuer, otherTenant = "https://other-issuer.example.test/member-logout", "provider-logout-tenant"
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ($1, 'Other login tenant')`, otherTenant)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id)
		SELECT $1, $2, user_id FROM tenant_members WHERE (tenant_id,id)=($3,$4)`, otherTenant, "shared-member", actor.TenantID, actor.MemberID)
	must(t, err)
	must(t, identityServiceForTest(repo).BindMemberOIDC(ctx, actor.TenantID, actor.MemberID, issuer, subject))
	must(t, identityServiceForTest(repo).BindMemberOIDC(ctx, actor.TenantID, actor.MemberID, otherIssuer, subject))

	create := func(tenant, issuing string, provider identityfixture.MemberSessionProvider) identityfixture.MemberSessionCredential {
		credential, err := identityServiceForTest(repo).CreateMemberSession(ctx, tenant, issuing, subject, provider)
		must(t, err)
		return credential
	}
	provider := identityfixture.MemberSessionProvider{ClientID: "ones-client", SessionID: "opaque-provider-session"}
	primary := create(actor.TenantID, issuer, provider)
	crossTenant := create(otherTenant, issuer, provider)
	newSID := create(actor.TenantID, issuer, identityfixture.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "fresh-sid"})
	newClient := create(actor.TenantID, issuer, identityfixture.MemberSessionProvider{ClientID: "other-client", SessionID: provider.SessionID})
	newIssuer := create(actor.TenantID, otherIssuer, provider)
	noSID := create(actor.TenantID, issuer, identityfixture.MemberSessionProvider{ClientID: provider.ClientID})
	sessionDigest := sha256.Sum256([]byte(primary.Token))
	var rowJSON string
	must(t, db.QueryRowContext(ctx, `SELECT to_jsonb(member_sessions)::text FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&rowJSON))
	if strings.Contains(rowJSON, provider.SessionID) || strings.Contains(rowJSON, primary.Token) {
		t.Fatal("local session retained a raw provider SID or cookie")
	}

	must(t, identityServiceForTest(repo).RevokeMemberProviderSession(ctx, issuer, provider, "unmatched-subject"))
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, primary.Token)
	must(t, err)
	anotherLocal := create(actor.TenantID, issuer, provider)
	must(t, identityServiceForTest(repo).RevokeMemberProviderSession(ctx, issuer, provider, subject))
	for _, credential := range []identityfixture.MemberSessionCredential{primary, crossTenant, anotherLocal} {
		_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, credential.Token)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
	}
	for _, credential := range []identityfixture.MemberSessionCredential{newSID, newClient, newIssuer, noSID} {
		_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, credential.Token)
		must(t, err)
	}
	var revokedAt time.Time
	must(t, db.QueryRowContext(ctx, `SELECT revoked_at FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&revokedAt))
	must(t, identityServiceForTest(repo).RevokeMemberProviderSession(ctx, issuer, provider, subject))
	var repeatedAt time.Time
	must(t, db.QueryRowContext(ctx, `SELECT revoked_at FROM member_sessions WHERE digest = $1`, sessionDigest[:]).Scan(&repeatedAt))
	if !repeatedAt.Equal(revokedAt) {
		t.Fatal("replayed logout changed the original revocation time")
	}
	_, err = identityServiceForTest(repo).CreateMemberSession(ctx, otherTenant, issuer, subject, provider)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_login")

	t.Run("callback first and logout revokes the newly committed session", func(t *testing.T) {
		provider := identityfixture.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "sid-created-before-logout"}
		blocker, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer blocker.Rollback()
		var blockerPID int
		must(t, blocker.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM tenant_members
			WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, actor.TenantID, actor.MemberID).Scan(&blockerPID))

		var credential identityfixture.MemberSessionCredential
		callback := make(chan error, 1)
		go func() {
			var err error
			credential, err = identityServiceForTest(repo).CreateMemberSession(ctx, actor.TenantID, issuer, subject, provider)
			callback <- err
		}()
		callbackPID := waitForProviderSessionBlocker(t, ctx, db, blockerPID, callback)
		logout := make(chan error, 1)
		go func() {
			logout <- identityServiceForTest(repo).RevokeMemberProviderSession(ctx, issuer, provider, subject)
		}()
		waitForProviderSessionBlocker(t, ctx, db, callbackPID, logout)
		must(t, blocker.Commit())
		select {
		case err := <-callback:
			must(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case err := <-logout:
			must(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, credential.Token)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
	})

	t.Run("logout first and callback waits for committed cancellation", func(t *testing.T) {
		provider := identityfixture.MemberSessionProvider{ClientID: provider.ClientID, SessionID: "sid-before-first-local-session"}
		blocker, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer blocker.Rollback()
		_, err = blocker.ExecContext(ctx, `LOCK TABLE member_oidc_session_revocations IN SHARE MODE`)
		must(t, err)
		var blockerPID int
		must(t, blocker.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID))

		logout := make(chan error, 1)
		go func() { logout <- identityServiceForTest(repo).RevokeMemberProviderSession(ctx, issuer, provider, "") }()
		logoutPID := waitForProviderSessionBlocker(t, ctx, db, blockerPID, logout)
		callback := make(chan error, 1)
		go func() {
			_, err := identityServiceForTest(repo).CreateMemberSession(ctx, otherTenant, issuer, subject, provider)
			callback <- err
		}()
		waitForProviderSessionBlocker(t, ctx, db, logoutPID, callback)
		must(t, blocker.Commit())
		select {
		case err := <-logout:
			must(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case err := <-callback:
			requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_login")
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
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE((SELECT pid FROM pg_stat_activity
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
