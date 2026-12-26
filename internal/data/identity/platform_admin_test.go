package identity_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func TestPlatformSettingsAndSignInOptionsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	tx := platformdb.NewTxManager(db)
	withoutKey := identity.NewService(tx)
	svc := identity.NewService(tx, identity.WithSecrets(newTestSecrets(t)))

	adminCreated, err := svc.CreatePlatformAdmin(ctx, "platform.admin@example.test", "Platform Admin")
	mustIdentity(t, err)
	adminSession, err := svc.CompleteAccountPasswordSetup(ctx, adminCreated.Setup.Token, "platform admin password 123")
	mustIdentity(t, err)

	normalOrg, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "normal-org", Name: "Normal Org", OwnerEmail: "normal.user@example.test", OwnerName: "Normal User",
	})
	mustIdentity(t, err)
	normalSession, err := svc.CompleteAccountPasswordSetup(ctx, normalOrg.Setup.Token, "normal user password 123")
	mustIdentity(t, err)

	// Defaults differ by address mode when no platform_settings row exists.
	subDefaults, err := svc.PlatformSettings(ctx, adminSession.Token, false)
	mustIdentity(t, err)
	if !subDefaults.RegistrationOpen ||
		subDefaults.OrganizationCreation != identitybiz.OrganizationCreationAnyAccount ||
		!slices.Equal(subDefaults.AllowedMethods, []string{"password", "code", "sso"}) ||
		subDefaults.Revision != 0 {
		t.Fatalf("unexpected subdomain defaults: %+v", subDefaults)
	}

	singleDefaults, err := svc.PlatformSettings(ctx, adminSession.Token, true)
	mustIdentity(t, err)
	if singleDefaults.RegistrationOpen ||
		singleDefaults.OrganizationCreation != identitybiz.OrganizationCreationPlatformAdmin ||
		!slices.Equal(singleDefaults.AllowedMethods, []string{"password", "code", "sso"}) ||
		singleDefaults.Revision != 0 {
		t.Fatalf("unexpected single-address defaults: %+v", singleDefaults)
	}

	// Sign-in options reflect both address mode defaults and key availability.
	subOpts, err := svc.AccountSignInOptions(ctx, false)
	mustIdentity(t, err)
	if !subOpts.Password || !subOpts.Code || !subOpts.Registration {
		t.Fatalf("unexpected subdomain sign-in options: %+v", subOpts)
	}
	singleOpts, err := svc.AccountSignInOptions(ctx, true)
	mustIdentity(t, err)
	if !singleOpts.Password || !singleOpts.Code || singleOpts.Registration {
		t.Fatalf("unexpected single-address sign-in options: %+v", singleOpts)
	}
	noKeyOpts, err := withoutKey.AccountSignInOptions(ctx, false)
	mustIdentity(t, err)
	if !noKeyOpts.Password || noKeyOpts.Code || noKeyOpts.Registration {
		t.Fatalf("unexpected sign-in options without key: %+v", noKeyOpts)
	}

	// Normal accounts are refused from reading or writing platform settings.
	_, err = svc.PlatformSettings(ctx, normalSession.Token, false)
	requireIdentityError(t, err, http.StatusForbidden, "platform_admin_required")
	_, err = svc.UpdatePlatformSettings(ctx, normalSession.Token, "req-normal", identitybiz.PlatformSettings{
		RegistrationOpen:     false,
		OrganizationCreation: identitybiz.OrganizationCreationPlatformAdmin,
		AllowedMethods:       []string{"password", "code"},
		Revision:             0,
	})
	requireIdentityError(t, err, http.StatusForbidden, "platform_admin_required")

	// Invalid payloads are rejected.
	for _, bad := range []identitybiz.PlatformSettings{
		{RegistrationOpen: true, OrganizationCreation: "any_account", AllowedMethods: []string{"sso"}, Revision: 0},
		{RegistrationOpen: true, OrganizationCreation: "any_account", AllowedMethods: []string{}, Revision: 0},
		{RegistrationOpen: true, OrganizationCreation: "any_account", AllowedMethods: []string{"password", "password"}, Revision: 0},
		{RegistrationOpen: true, OrganizationCreation: "any_account", AllowedMethods: []string{"password", "magic"}, Revision: 0},
		{RegistrationOpen: true, OrganizationCreation: "everyone", AllowedMethods: []string{"password"}, Revision: 0},
	} {
		_, err = svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-bad", bad)
		requireIdentityError(t, err, http.StatusBadRequest, "invalid_platform_settings")
	}

	_, err = withoutKey.UpdatePlatformSettings(ctx, adminSession.Token, "req-no-key", identitybiz.PlatformSettings{
		OrganizationCreation: identitybiz.OrganizationCreationPlatformAdmin, AllowedMethods: []string{"code"},
	})
	requireIdentityError(t, err, http.StatusConflict, "identity_key_not_configured")

	// Updating requires a sign-in within the last 15 minutes.
	execIdentity(t, ctx, db, `UPDATE account_sessions SET authenticated_at=statement_timestamp()-interval '16 minutes' WHERE user_id=$1`, adminSession.UserID)
	_, err = svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-stale-auth", identitybiz.PlatformSettings{
		RegistrationOpen:     false,
		OrganizationCreation: identitybiz.OrganizationCreationPlatformAdmin,
		AllowedMethods:       []string{"password", "code"},
		Revision:             0,
	})
	requireIdentityError(t, err, http.StatusForbidden, "recent_authentication_required")
	execIdentity(t, ctx, db, `UPDATE account_sessions SET authenticated_at=statement_timestamp() WHERE user_id=$1`, adminSession.UserID)

	// Stale revision against defaults is rejected.
	_, err = svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-bad-rev", identitybiz.PlatformSettings{
		RegistrationOpen:     false,
		OrganizationCreation: identitybiz.OrganizationCreationPlatformAdmin,
		AllowedMethods:       []string{"password", "code"},
		Revision:             1,
	})
	requireIdentityError(t, err, http.StatusConflict, "stale_platform_settings")

	// First update from revision 0 writes revision 1 and an empty-tenant audit event.
	updated, err := svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-update-1", identitybiz.PlatformSettings{
		RegistrationOpen:     false,
		OrganizationCreation: identitybiz.OrganizationCreationPlatformAdmin,
		AllowedMethods:       []string{"code", "password"},
		Revision:             0,
	})
	mustIdentity(t, err)
	if updated.RegistrationOpen ||
		updated.OrganizationCreation != identitybiz.OrganizationCreationPlatformAdmin ||
		!slices.Equal(updated.AllowedMethods, []string{"password", "code"}) ||
		updated.Revision != 1 {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}
	var auditCount int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM identity_audit_events
		WHERE tenant_id='' AND actor_member_id IS NULL AND request_id='req-update-1' AND action='platform_settings_updated'`).Scan(&auditCount))
	if auditCount != 1 {
		t.Fatalf("platform audit count = %d, want 1", auditCount)
	}

	// An old revision is refused with stale_platform_settings.
	_, err = svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-old-rev", identitybiz.PlatformSettings{
		RegistrationOpen:     true,
		OrganizationCreation: identitybiz.OrganizationCreationAnyAccount,
		AllowedMethods:       []string{"password"},
		Revision:             0,
	})
	requireIdentityError(t, err, http.StatusConflict, "stale_platform_settings")

	// Next update with revision 1 succeeds and advances to revision 2.
	second, err := svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-update-2", identitybiz.PlatformSettings{
		RegistrationOpen:     true,
		OrganizationCreation: identitybiz.OrganizationCreationAnyAccount,
		AllowedMethods:       []string{"password"},
		Revision:             1,
	})
	mustIdentity(t, err)
	if !second.RegistrationOpen ||
		second.OrganizationCreation != identitybiz.OrganizationCreationAnyAccount ||
		!slices.Equal(second.AllowedMethods, []string{"password"}) ||
		second.Revision != 2 {
		t.Fatalf("unexpected second settings: %+v", second)
	}
	loaded, err := svc.PlatformSettings(ctx, adminSession.Token, true)
	mustIdentity(t, err)
	if !loaded.RegistrationOpen || loaded.Revision != 2 {
		t.Fatalf("stored settings should override single-address defaults: %+v", loaded)
	}
}

func TestSignInMethodsRefusedByPlatformAndOrganizationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	provider := identity.NewProviderFixture(t)
	svc := identity.NewService(
		platformdb.NewTxManager(db),
		identity.WithSecrets(newTestSecrets(t)),
		identity.WithOIDCClient(provider.Client()),
	)
	sender := &captureMailSender{}

	adminCreated, err := svc.CreatePlatformAdmin(ctx, "policy.admin@example.test", "Policy Admin")
	mustIdentity(t, err)
	adminSession, err := svc.CompleteAccountPasswordSetup(ctx, adminCreated.Setup.Token, "policy admin password 123")
	mustIdentity(t, err)

	const ownerEmail, memberEmail, password = "org.owner@example.test", "org.member@example.test", "strong method test password"
	org, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "method-org", Name: "Method Org", OwnerEmail: ownerEmail, OwnerName: "Org Owner",
	})
	mustIdentity(t, err)
	ownerAccount, err := svc.CompleteAccountPasswordSetup(ctx, org.Setup.Token, password)
	mustIdentity(t, err)
	_, ownerMemberSession, err := svc.AccountPasswordLogin(ctx, org.TenantID, identitybiz.PasswordLoginInput{Login: ownerEmail, Password: password})
	mustIdentity(t, err)
	ownerSubject, err := authz.NewMemberSubject(org.TenantID, org.MemberID)
	mustIdentity(t, err)

	// Add a regular personal member and a managed member.
	memberUser := seedPersonalTestAccount(t, ctx, db, "Personal Member", "")
	mustIdentity(t, svc.SetAccountContact(ctx, memberUser, "email", memberEmail))
	memberSetup, err := svc.OperatorPersonalPasswordSetup(ctx, "email", memberEmail)
	mustIdentity(t, err)
	_, err = svc.CompleteAccountPasswordSetup(ctx, memberSetup.Token, password)
	mustIdentity(t, err)
	attachPersonalTestMember(t, ctx, db, org.TenantID, memberUser)

	managed, err := svc.CreateTenantMember(ctx, ownerSubject, "req-managed", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Managed Member", Login: "managed-method",
	})
	mustIdentity(t, err)
	managedSetup, err := svc.IssuePasswordSetup(ctx, ownerSubject, managed.ID)
	mustIdentity(t, err)
	managedSession, err := svc.CompleteMemberPasswordSetup(ctx, org.TenantID, managedSetup.Token, password)
	mustIdentity(t, err)

	// Configure and activate an OIDC connection, then link the managed member.
	secret := provider.Secret
	conn, err := svc.CreateIdentityConnection(ctx, ownerSubject, "req-conn", ownerMemberSession.Token, identitybiz.IdentityConnectionInput{
		Name: "Corp SSO", Issuer: provider.URL, ClientID: "aster", ClientSecret: &secret,
	})
	mustIdentity(t, err)
	testStart, err := svc.StartConnectionTest(ctx, ownerSubject, ownerMemberSession.Token, conn.ID, connectionOrigin)
	mustIdentity(t, err)
	testState, testCode := provider.Authorize(t, testStart.URL, "owner-sub", nil)
	_, err = svc.CompleteConnection(ctx, org.TenantID, conn.ID, connectionOrigin, "req-test", identitybiz.ConnectionReturn{
		State: testState, Code: testCode, BrowserToken: testStart.BrowserToken,
	})
	mustIdentity(t, err)
	conn, err = svc.SetIdentityConnectionActive(ctx, ownerSubject, "req-act", ownerMemberSession.Token, conn.ID, true)
	mustIdentity(t, err)

	managedSubject, err := authz.NewMemberSubject(org.TenantID, managed.ID)
	mustIdentity(t, err)
	linkStart, err := svc.StartIdentityLink(ctx, managedSubject, conn.ID, connectionOrigin)
	mustIdentity(t, err)
	linkState, linkCode := provider.Authorize(t, linkStart.URL, "managed-sub", nil)
	_, err = svc.CompleteConnection(ctx, org.TenantID, conn.ID, connectionOrigin, "req-link", identitybiz.ConnectionReturn{
		State: linkState, Code: linkCode, BrowserToken: linkStart.BrowserToken,
	})
	mustIdentity(t, err)

	// Keep an existing OIDC session to verify existing sessions continue after method changes.
	ssoStart, err := svc.StartConnectionSignIn(ctx, org.TenantID, conn.ID, connectionOrigin)
	mustIdentity(t, err)
	ssoState, ssoCode := provider.Authorize(t, ssoStart.URL, "managed-sub", nil)
	ssoOutcome, err := svc.CompleteConnection(ctx, org.TenantID, conn.ID, connectionOrigin, "req-sso-1", identitybiz.ConnectionReturn{
		State: ssoState, Code: ssoCode, BrowserToken: ssoStart.BrowserToken,
	})
	mustIdentity(t, err)

	var rev int64
	setMethods := func(methods ...string) {
		t.Helper()
		updated, err := svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-methods", identitybiz.PlatformSettings{
			RegistrationOpen:     true,
			OrganizationCreation: identitybiz.OrganizationCreationAnyAccount,
			AllowedMethods:       methods,
			Revision:             rev,
		})
		mustIdentity(t, err)
		rev = updated.Revision
	}

	// 1. Platform disables password: password login, account password login, and password reset are refused.
	setMethods("code", "sso")
	_, err = svc.PasswordLogin(ctx, org.TenantID, identitybiz.PasswordLoginInput{Login: "managed-method", Password: password})
	requireIdentityError(t, err, http.StatusForbidden, "sign_in_method_disabled")
	_, _, err = svc.AccountPasswordLogin(ctx, org.TenantID, identitybiz.PasswordLoginInput{Login: ownerEmail, Password: password})
	requireIdentityError(t, err, http.StatusForbidden, "sign_in_method_disabled")

	resetChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeResetPassword, Kind: "email", Target: memberEmail,
	})
	mustIdentity(t, err)
	resetMail := deliverVerificationCode(t, ctx, svc, sender)
	_, err = svc.ResetAccountPassword(ctx, resetChallenge.ChallengeID, resetMail.code, resetChallenge.BrowserToken, "new blocked password 123")
	requireIdentityError(t, err, http.StatusForbidden, "sign_in_method_disabled")

	orgMethods, err := svc.SignInMethods(ctx, org.TenantID)
	mustIdentity(t, err)
	if orgMethods.Password || len(orgMethods.Connections) != 1 {
		t.Fatalf("unexpected org sign-in methods when password disabled: %+v", orgMethods)
	}
	// Existing sessions continue while password sign-in is disabled.
	if _, err := svc.ResolveAccountSession(ctx, ownerAccount.Token); err != nil {
		t.Fatalf("existing account session broke: %v", err)
	}
	if _, err := svc.ResolveMemberSession(ctx, org.TenantID, managedSession.Token); err != nil {
		t.Fatalf("existing member session broke: %v", err)
	}

	// 2. Platform disables code: code sign-in is refused, while password reset stays possible when password is allowed.
	setMethods("password", "sso")
	codeChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: memberEmail,
	})
	mustIdentity(t, err)
	codeMail := deliverVerificationCode(t, ctx, svc, sender)
	_, _, err = svc.AccountCodeLogin(ctx, org.TenantID, codeChallenge.ChallengeID, codeMail.code, codeChallenge.BrowserToken)
	requireIdentityError(t, err, http.StatusForbidden, "sign_in_method_disabled")

	// Password reset succeeds because password is allowed even though code sign-in is disabled.
	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds' WHERE target=$1`, memberEmail)
	resetAllowed, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeResetPassword, Kind: "email", Target: memberEmail,
	})
	mustIdentity(t, err)
	resetAllowedMail := deliverVerificationCode(t, ctx, svc, sender)
	const updatedPassword = "reset while code disabled 123"
	_, err = svc.ResetAccountPassword(ctx, resetAllowed.ChallengeID, resetAllowedMail.code, resetAllowed.BrowserToken, updatedPassword)
	mustIdentity(t, err)

	// 3. Platform disables SSO: both starting and completing an in-flight OIDC sign-in are refused.
	inFlight, err := svc.StartConnectionSignIn(ctx, org.TenantID, conn.ID, connectionOrigin)
	mustIdentity(t, err)
	inFlightState, inFlightCode := provider.Authorize(t, inFlight.URL, "managed-sub", nil)
	setMethods("password", "code")

	_, err = svc.StartConnectionSignIn(ctx, org.TenantID, conn.ID, connectionOrigin)
	requireIdentityError(t, err, http.StatusForbidden, "sign_in_method_disabled")
	_, err = svc.CompleteConnection(ctx, org.TenantID, conn.ID, connectionOrigin, "req-sso-blocked", identitybiz.ConnectionReturn{
		State: inFlightState, Code: inFlightCode, BrowserToken: inFlight.BrowserToken,
	})
	requireIdentityError(t, err, http.StatusForbidden, "sign_in_method_disabled")
	orgMethods, err = svc.SignInMethods(ctx, org.TenantID)
	mustIdentity(t, err)
	if !orgMethods.Password || len(orgMethods.Connections) != 0 {
		t.Fatalf("unexpected org sign-in methods when sso disabled: %+v", orgMethods)
	}
	// Existing OIDC session continues.
	if _, err := svc.ResolveMemberSession(ctx, org.TenantID, ssoOutcome.Session.Token); err != nil {
		t.Fatalf("existing oidc session broke: %v", err)
	}

	// 4. Organization policy refusals preserve their existing codes when platform allows all methods.
	setMethods("password", "code", "sso")
	_, err = svc.UpdateSignInPolicy(ctx, ownerSubject, "req-org-sso-only", ownerMemberSession.Token, identitybiz.SignInPolicyInput{
		PasswordEnabled: false, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, ExpectedRevision: 0,
	})
	mustIdentity(t, err)

	// Organization password refusal keeps password_sign_in_disabled.
	_, err = svc.PasswordLogin(ctx, org.TenantID, identitybiz.PasswordLoginInput{Login: "managed-method", Password: password})
	requireIdentityError(t, err, http.StatusForbidden, "password_sign_in_disabled")

	// Organization refusal on code/password ticket handoff keeps password_sign_in_disabled.
	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds' WHERE target=$1`, memberEmail)
	memberCodeChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: memberEmail,
	})
	mustIdentity(t, err)
	memberCodeMail := deliverVerificationCode(t, ctx, svc, sender)
	codeAccount, codeMember, err := svc.AccountCodeLogin(ctx, org.TenantID, memberCodeChallenge.ChallengeID, memberCodeMail.code, memberCodeChallenge.BrowserToken)
	mustIdentity(t, err)
	if codeAccount.Token == "" || codeMember != nil {
		t.Fatalf("org password_enabled=false should withhold member session on code login: member=%+v", codeMember)
	}
	startTicket, err := svc.StartSignIn(ctx, org.TenantID)
	mustIdentity(t, err)
	ticket, _, err := svc.IssueSignInTicket(ctx, codeAccount.Token, identitybiz.SignInTicketInput{State: startTicket.State})
	mustIdentity(t, err)
	_, err = svc.RedeemSignInTicket(ctx, org.TenantID, startTicket.State, ticket, startTicket.BrowserToken, "req-redeem")
	requireIdentityError(t, err, http.StatusForbidden, "password_sign_in_disabled")

	// Organization disabling OIDC connection keeps identity_connection_not_found / invalid_connection_sign_in.
	_, err = svc.UpdateSignInPolicy(ctx, ownerSubject, "req-org-pwd-on", ownerMemberSession.Token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, ExpectedRevision: 1,
	})
	mustIdentity(t, err)
	orgInFlight, err := svc.StartConnectionSignIn(ctx, org.TenantID, conn.ID, connectionOrigin)
	mustIdentity(t, err)
	orgInFlightState, orgInFlightCode := provider.Authorize(t, orgInFlight.URL, "managed-sub", nil)
	_, err = svc.SetIdentityConnectionActive(ctx, ownerSubject, "req-disable-conn", ownerMemberSession.Token, conn.ID, false)
	mustIdentity(t, err)
	_, err = svc.StartConnectionSignIn(ctx, org.TenantID, conn.ID, connectionOrigin)
	requireIdentityError(t, err, http.StatusNotFound, "identity_connection_not_found")
	_, err = svc.CompleteConnection(ctx, org.TenantID, conn.ID, connectionOrigin, "req-conn-disabled", identitybiz.ConnectionReturn{
		State: orgInFlightState, Code: orgInFlightCode, BrowserToken: orgInFlight.BrowserToken,
	})
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_connection_sign_in")
}
