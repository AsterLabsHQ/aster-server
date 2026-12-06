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

	mustIdentity(t, svc.ChangePassword(ctx, member, second.Token, password, replacement))
	_, err = svc.ResolveMemberSession(ctx, first.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveMemberSession(ctx, second.Token)
	mustIdentity(t, err)
	_, err = signIn(password)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = signIn(replacement)
	mustIdentity(t, err)
}
