package identity_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func managedPasswordFixture(t *testing.T, ctx context.Context, db *sql.DB) (*identity.Service, authz.Subject, authz.Subject) {
	t.Helper()
	svc := identity.NewService(platformdb.NewTxManager(db))
	created, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "password-fixture", Name: "Password fixture", OwnerLogin: "fixture-owner", OwnerName: "Fixture owner",
	})
	mustIdentity(t, err)
	admin, err := authz.NewMemberSubject(created.TenantID, created.MemberID)
	mustIdentity(t, err)
	member, err := svc.CreateTenantMember(ctx, admin, "t1-test", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Managed member", Login: "old-login",
	})
	mustIdentity(t, err)
	subject, err := authz.NewMemberSubject(created.TenantID, member.ID)
	mustIdentity(t, err)
	return svc, admin, subject
}

func TestPasswordLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc, admin, member := managedPasswordFixture(t, ctx, db)
	tenantID, memberID := member.TenantID(), member.MemberID()
	const login, password, replacement = "member-login", "correct horse battery", "another staple entirely"

	_, err := svc.SetTenantMemberLogin(ctx, admin, memberID, "member@example.test")
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_login")
	entry, err := svc.SetTenantMemberLogin(ctx, admin, memberID, " Member-Login ")
	mustIdentity(t, err)
	if entry.Login == nil || *entry.Login != login || entry.LoginActivated {
		t.Fatal("renaming must normalize the login without activating a password")
	}
	_, err = svc.IssuePasswordSetup(ctx, member, memberID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	previous, err := svc.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	setup, err := svc.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	_, err = svc.MemberPasswordSetup(ctx, tenantID, previous.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = svc.MemberPasswordSetup(ctx, "another-tenant", setup.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = svc.AccountPasswordSetup(ctx, setup.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	invitation, err := svc.MemberPasswordSetup(ctx, tenantID, setup.Token)
	mustIdentity(t, err)
	if invitation.Login != login || invitation.MemberName != "Managed member" || !invitation.ExpiresAt.Equal(setup.ExpiresAt) {
		t.Fatalf("incorrect setup invitation: %+v", invitation)
	}
	_, err = svc.CompleteMemberPasswordSetup(ctx, tenantID, setup.Token, "short")
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_password")
	first, err := svc.CompleteMemberPasswordSetup(ctx, tenantID, setup.Token, password)
	mustIdentity(t, err)
	if first.MemberID != memberID || first.TenantID != tenantID {
		t.Fatal("setup did not issue target member session")
	}
	_, err = svc.CompleteMemberPasswordSetup(ctx, tenantID, setup.Token, replacement)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")

	signIn := func(secret string) (identitybiz.MemberSessionCredential, error) {
		return svc.PasswordLogin(ctx, tenantID, identitybiz.PasswordLoginInput{Login: login, Password: secret})
	}
	for range 5 {
		_, err := signIn("an incorrect password")
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	}
	_, err = signIn(password)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	expirePasswordLock(t, ctx, db, tenantID, login)
	second, err := signIn(password)
	mustIdentity(t, err)
	requireNoPasswordFailures(t, ctx, db, tenantID, login)

	unused, err := svc.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	rotated, err := svc.ChangePassword(ctx, member, second.Token, password, replacement)
	mustIdentity(t, err)
	_, err = svc.MemberPasswordSetup(ctx, tenantID, unused.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	for _, token := range []string{first.Token, second.Token} {
		_, err = svc.ResolveMemberSession(ctx, tenantID, token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	}
	_, err = svc.ResolveMemberSession(ctx, tenantID, rotated.Token)
	mustIdentity(t, err)
	_, err = signIn(password)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = signIn(replacement)
	mustIdentity(t, err)
	execIdentity(t, ctx, db, `UPDATE member_sessions
		SET authenticated_at=statement_timestamp()-interval '10 hours',
		created_at=statement_timestamp()-interval '9 hours',expires_at=statement_timestamp()-interval '1 hour'
		WHERE tenant_id=$1 AND revoked_at IS NOT NULL`, tenantID)
	cleaned, err := svc.CleanupExpiredMemberSessions(ctx)
	mustIdentity(t, err)
	if cleaned != 2 {
		t.Fatalf("expired session cleanup touched %d sessions", cleaned)
	}
	_, err = svc.ResolveMemberSession(ctx, tenantID, rotated.Token)
	mustIdentity(t, err)
}

func TestPlatformAdminCredentialBoundaryOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db))
	const email = "platform.owner@example.test"
	created, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "platform-owner", Name: "Platform owner", OwnerEmail: email, OwnerName: "Personal owner",
	})
	mustIdentity(t, err)
	owner, err := authz.NewMemberSubject(created.TenantID, created.MemberID)
	mustIdentity(t, err)
	_, err = svc.CreatePlatformAdmin(ctx, email, "Personal owner")
	mustIdentity(t, err)

	_, err = svc.SetTenantMemberLogin(ctx, owner, created.MemberID, "renamed-platform")
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = svc.IssuePasswordSetup(ctx, owner, created.MemberID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	opSetup, err := svc.OperatorPersonalPasswordSetup(ctx, "email", email)
	mustIdentity(t, err)
	_, err = svc.AccountPasswordSetup(ctx, created.Setup.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	account, err := svc.CompleteAccountPasswordSetup(ctx, opSetup.Token, "operator recovered pass")
	mustIdentity(t, err)
	tx, err := db.BeginTx(ctx, nil)
	mustIdentity(t, err)
	defer tx.Rollback()
	adminID, err := svc.RequirePlatformAdminSessionTx(ctx, tx, account.Token)
	mustIdentity(t, err)
	if adminID.String() != account.UserID {
		t.Fatal("platform authority does not identify the account")
	}
}

func TestAnonymousPasswordRejectionAndAuthenticatedLockoutOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc, admin, member := managedPasswordFixture(t, ctx, db)
	tenantID, memberID := member.TenantID(), member.MemberID()
	const login, password, replacement = "old-login", "correct horse battery", "another staple entirely"
	setup, err := svc.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	session, err := svc.CompleteMemberPasswordSetup(ctx, tenantID, setup.Token, password)
	mustIdentity(t, err)
	_, err = svc.CreateTenantMember(ctx, admin, "password-lockout-test", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Unconfigured", Login: "unconfigured-login",
	})
	mustIdentity(t, err)
	for range 5 {
		_, err := svc.ChangePassword(ctx, member, session.Token, "wrong-current-pass", replacement)
		requireIdentityError(t, err, http.StatusForbidden, "invalid_current_password")
	}
	_, err = svc.ChangePassword(ctx, member, session.Token, password, replacement)
	requireIdentityError(t, err, http.StatusTooManyRequests, "login_temporarily_locked")
	restarted := identity.NewService(platformdb.NewTxManager(db))
	for _, candidate := range []string{login, "absent-login", "unconfigured-login"} {
		response, err := restarted.PasswordLogin(ctx, tenantID, identitybiz.PasswordLoginInput{Login: candidate, Password: password})
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
		if response.Token != "" {
			t.Fatal("anonymous denial included a session")
		}
	}
	expirePasswordLock(t, ctx, db, tenantID, login)
	execIdentity(t, ctx, db, `UPDATE member_sessions SET authenticated_at=statement_timestamp()-interval '16 minutes'
		WHERE tenant_id=$1 AND member_id=$2`, tenantID, memberID)
	_, err = svc.ChangePassword(ctx, member, session.Token, password, replacement)
	requireIdentityError(t, err, http.StatusForbidden, "recent_authentication_required")
	fresh, err := restarted.PasswordLogin(ctx, tenantID, identitybiz.PasswordLoginInput{Login: login, Password: password})
	mustIdentity(t, err)
	_, err = svc.ChangePassword(ctx, member, fresh.Token, password, replacement)
	mustIdentity(t, err)
	requireNoPasswordFailures(t, ctx, db, tenantID, login)
}

func expirePasswordLock(t *testing.T, ctx context.Context, db *sql.DB, tenantID, login string) {
	t.Helper()
	execIdentity(t, ctx, db, `UPDATE account_passwords p SET locked_until=statement_timestamp()-interval '1 second'
		FROM managed_logins l WHERE l.user_id=p.user_id AND (l.tenant_id,l.login)=($1,$2)`, tenantID, login)
}

func requireNoPasswordFailures(t *testing.T, ctx context.Context, db *sql.DB, tenantID, login string) {
	t.Helper()
	var failures int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT p.failed_attempts FROM account_passwords p
		JOIN managed_logins l ON l.user_id=p.user_id WHERE (l.tenant_id,l.login)=($1,$2)`, tenantID, login).Scan(&failures))
	if failures != 0 {
		t.Fatalf("failed attempts=%d after password success", failures)
	}
}
