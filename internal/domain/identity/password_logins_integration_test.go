package identity_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
)

func TestPasswordLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db))

	const tenantID, adminID, memberID = "password-tenant", "password-admin", "password-member"
	const login, password, replacement = "member@example.test", "correct horse battery", "another staple entirely"
	seedIdentityTenant(t, ctx, db, tenantID)
	admin := seedIdentityMember(t, ctx, db, tenantID, adminID, true)
	member := seedIdentityMember(t, ctx, db, tenantID, memberID, false)

	entry, err := svc.SetTenantMemberLogin(ctx, admin, memberID, " Member@Example.TEST ")
	mustIdentity(t, err)
	if entry.Login == nil || *entry.Login != login || entry.LoginActivated {
		t.Fatal("setting a login must normalize it without activating a password")
	}
	_, err = svc.IssuePasswordSetup(ctx, member, memberID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")

	previous, err := svc.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	setup, err := svc.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	_, err = svc.PasswordSetupInvitation(ctx, previous.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	invitation, err := svc.PasswordSetupInvitation(ctx, setup.Token)
	mustIdentity(t, err)
	if invitation.Login != login || invitation.MemberName != memberID || !invitation.ExpiresAt.Equal(setup.ExpiresAt) {
		t.Fatal("setup invitation does not match the member and deadline")
	}
	_, err = svc.CompletePasswordSetup(ctx, setup.Token, "short")
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_password")
	first, err := svc.CompletePasswordSetup(ctx, setup.Token, password)
	mustIdentity(t, err)
	if first.TenantID != tenantID || first.MemberID != memberID {
		t.Fatal("setup did not sign in the target member")
	}
	_, err = svc.CompletePasswordSetup(ctx, setup.Token, replacement)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")

	signIn := func(secret string) (identity.MemberSessionCredential, error) {
		return svc.PasswordLogin(ctx, identity.PasswordLoginInput{Login: login, Password: secret, TenantID: tenantID})
	}
	for range 5 {
		_, err := signIn("an incorrect password")
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	}
	_, err = signIn(password)
	requireIdentityError(t, err, http.StatusTooManyRequests, "login_temporarily_locked")
	execIdentity(t, ctx, db, `UPDATE user_password_logins
		SET locked_until = clock_timestamp() - interval '1 second' WHERE login = $1`, login)
	second, err := signIn(password)
	mustIdentity(t, err)
	var failures int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT failed_attempts FROM user_password_logins WHERE login = $1`, login).Scan(&failures))
	if failures != 0 {
		t.Fatalf("successful login left %d recorded failures", failures)
	}

	unused, err := svc.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	mustIdentity(t, svc.ChangePassword(ctx, member, second.Token, password, replacement))
	_, err = svc.PasswordSetupInvitation(ctx, unused.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = svc.ResolveMemberSession(ctx, first.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveMemberSession(ctx, second.Token)
	mustIdentity(t, err)
	_, err = signIn(password)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = signIn(replacement)
	mustIdentity(t, err)
	execIdentity(t, ctx, db, `UPDATE member_sessions SET expires_at=clock_timestamp()-interval '1 minute'
		WHERE tenant_id=$1 AND revoked_at IS NOT NULL`, tenantID)
	cleaned, err := svc.CleanupExpiredMemberSessions(ctx)
	mustIdentity(t, err)
	if cleaned != 1 {
		t.Fatalf("expired session cleanup touched %d sessions", cleaned)
	}
	_, err = svc.ResolveMemberSession(ctx, second.Token)
	mustIdentity(t, err)
}

func TestPlatformAdminCredentialBoundaryOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db))

	const tenantID, tenantAdminID, platformMemberID = "pa-boundary-tenant", "pa-tenant-admin", "pa-platform-user"
	seedIdentityTenant(t, ctx, db, tenantID)
	tenantAdmin := seedIdentityMember(t, ctx, db, tenantID, tenantAdminID, true)
	seedIdentityMember(t, ctx, db, tenantID, platformMemberID, false)

	// Set login and issue a tenant-admin setup link before granting platform admin.
	_, err := svc.SetTenantMemberLogin(ctx, tenantAdmin, platformMemberID, "platform.user@example.test")
	mustIdentity(t, err)
	preGrantSetup, err := svc.IssuePasswordSetup(ctx, tenantAdmin, platformMemberID)
	mustIdentity(t, err)

	// Granting platform admin revokes all outstanding setup links for that account.
	mustIdentity(t, svc.GrantPlatformAdmin(ctx, tenantID, platformMemberID))

	_, err = svc.PasswordSetupInvitation(ctx, preGrantSetup.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = svc.CompletePasswordSetup(ctx, preGrantSetup.Token, "new-secret-password")
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")

	// Tenant admin cannot rename login or issue new setup links for a platform admin.
	_, err = svc.SetTenantMemberLogin(ctx, tenantAdmin, platformMemberID, "renamed.platform@example.test")
	requireIdentityError(t, err, http.StatusConflict, "account_is_platform_admin")
	_, err = svc.IssuePasswordSetup(ctx, tenantAdmin, platformMemberID)
	requireIdentityError(t, err, http.StatusConflict, "account_is_platform_admin")

	// Operator recovery path remains available for platform admin accounts.
	opSetup, err := svc.OperatorPasswordSetup(ctx, tenantID, platformMemberID)
	mustIdentity(t, err)
	if _, err := svc.CompletePasswordSetup(ctx, opSetup.Token, "operator-recovered-pass"); err != nil {
		t.Fatalf("operator recovery failed for platform admin: %v", err)
	}
}

func TestPasswordLoginAbsentLockoutAndChangePasswordThrottlingOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db))

	const tenantID, adminID, memberID, unconfiguredID = "throttle-tenant", "throttle-admin", "throttle-member", "throttle-unconfigured"
	const memberLogin, unconfiguredLogin, absentLogin = "active.user@example.test", "unconfigured.user@example.test", "unknown.user@example.test"
	const password, nextPassword = "correct-horse-battery", "next-staple-password"
	seedIdentityTenant(t, ctx, db, tenantID)
	admin := seedIdentityMember(t, ctx, db, tenantID, adminID, true)
	member := seedIdentityMember(t, ctx, db, tenantID, memberID, false)
	seedIdentityMember(t, ctx, db, tenantID, unconfiguredID, false)

	_, err := svc.SetTenantMemberLogin(ctx, admin, memberID, memberLogin)
	mustIdentity(t, err)
	setup, err := svc.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	session, err := svc.CompletePasswordSetup(ctx, setup.Token, password)
	mustIdentity(t, err)

	// Unconfigured login (row exists, password_hash is NULL).
	_, err = svc.SetTenantMemberLogin(ctx, admin, unconfiguredID, unconfiguredLogin)
	mustIdentity(t, err)

	// Nonexistent and unconfigured logins enforce the same 5-attempt lockout as configured logins.
	for _, candidateLogin := range []string{absentLogin, unconfiguredLogin} {
		for range 5 {
			_, err := svc.PasswordLogin(ctx, identity.PasswordLoginInput{Login: candidateLogin, Password: "wrong-password"})
			requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
		}
		_, err := svc.PasswordLogin(ctx, identity.PasswordLoginInput{Login: candidateLogin, Password: "wrong-password"})
		requireIdentityError(t, err, http.StatusTooManyRequests, "login_temporarily_locked")
	}

	// ChangePassword shares failed_attempts and locked_until with PasswordLogin.
	for range 5 {
		err := svc.ChangePassword(ctx, member, session.Token, "wrong-current-pass", nextPassword)
		requireIdentityError(t, err, http.StatusForbidden, "invalid_current_password")
	}
	err = svc.ChangePassword(ctx, member, session.Token, password, nextPassword)
	requireIdentityError(t, err, http.StatusTooManyRequests, "login_temporarily_locked")
	_, err = svc.PasswordLogin(ctx, identity.PasswordLoginInput{Login: memberLogin, Password: password, TenantID: tenantID})
	requireIdentityError(t, err, http.StatusTooManyRequests, "login_temporarily_locked")

	// After lockout expires, a valid ChangePassword succeeds and clears failed_attempts.
	execIdentity(t, ctx, db, `UPDATE user_password_logins SET locked_until = clock_timestamp() - interval '1 second' WHERE login = $1`, memberLogin)
	mustIdentity(t, svc.ChangePassword(ctx, member, session.Token, password, nextPassword))
	var failures int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT failed_attempts FROM user_password_logins WHERE login = $1`, memberLogin).Scan(&failures))
	if failures != 0 {
		t.Fatalf("successful password change left %d recorded failures", failures)
	}
}
