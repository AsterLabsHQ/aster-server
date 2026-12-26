package identity_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func TestAccountOrganizationCreationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db), identity.WithSecrets(newTestSecrets(t)))

	newAccountSession := func(name, email string) (string, string) {
		t.Helper()
		userID := seedPersonalTestAccount(t, ctx, db, name, "")
		mustIdentity(t, svc.SetAccountContact(ctx, userID, "email", email))
		setup, err := svc.OperatorPersonalPasswordSetup(ctx, "email", email)
		mustIdentity(t, err)
		cred, err := svc.CompleteAccountPasswordSetup(ctx, setup.Token, "org creator password 123")
		mustIdentity(t, err)
		return userID.String(), cred.Token
	}

	creatorID, creatorSession := newAccountSession("Org Creator", "creator@example.test")

	// Success: creator becomes owner, audit event is written, account center lists it, and ticket handoff works.
	first, err := svc.CreateAccountOrganization(ctx, creatorSession, "req-org-1", false, identitybiz.CreateAccountOrganizationInput{
		Name: "Alpha Studio", Slug: "alpha-studio",
	})
	mustIdentity(t, err)
	if first.TenantID == "" || first.MemberID == "" || first.Slug != "alpha-studio" {
		t.Fatalf("unexpected created org: %+v", first)
	}
	var createdBy, role string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT created_by_user_id::text FROM tenants WHERE id=$1`, first.TenantID).Scan(&createdBy))
	if createdBy != creatorID {
		t.Fatalf("created_by_user_id = %q, want %q", createdBy, creatorID)
	}
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT role FROM tenant_admins WHERE (tenant_id,member_id)=($1,$2)`, first.TenantID, first.MemberID).Scan(&role))
	if role != "owner" {
		t.Fatalf("creator role = %q, want owner", role)
	}
	var auditCount int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM identity_audit_events
		WHERE tenant_id=$1 AND actor_member_id=$2 AND request_id='req-org-1' AND action='organization_created'`,
		first.TenantID, first.MemberID).Scan(&auditCount))
	if auditCount != 1 {
		t.Fatalf("organization_created audit count = %d, want 1", auditCount)
	}
	orgs, err := svc.AccountOrganizations(ctx, creatorSession)
	mustIdentity(t, err)
	if len(orgs) != 1 || orgs[0].TenantID != first.TenantID || orgs[0].Slug != "alpha-studio" {
		t.Fatalf("account organizations = %+v", orgs)
	}
	attempt, err := svc.StartSignIn(ctx, first.TenantID)
	mustIdentity(t, err)
	ticket, _, err := svc.IssueSignInTicket(ctx, creatorSession, identitybiz.SignInTicketInput{State: attempt.State})
	mustIdentity(t, err)
	entered, err := svc.RedeemSignInTicket(ctx, first.TenantID, attempt.State, ticket, attempt.BrowserToken, "req-redeem")
	mustIdentity(t, err)
	if entered.TenantID != first.TenantID || entered.MemberID != first.MemberID || !entered.TenantAdmin {
		t.Fatalf("unexpected ticket handoff session: %+v", entered)
	}

	// Duplicate slug, reserved slugs, and invalid name preserve existing codes.
	_, err = svc.CreateAccountOrganization(ctx, creatorSession, "req-dup", false, identitybiz.CreateAccountOrganizationInput{
		Name: "Duplicate", Slug: "alpha-studio",
	})
	requireIdentityError(t, err, http.StatusConflict, "tenant_slug_taken")

	for _, reserved := range []string{
		"account", "api", "www", "admin",
		"static", "assets", "cdn", "mail", "smtp", "app",
		"login", "sso", "auth", "status", "help", "docs",
		"support", "platform", "system", "root",
	} {
		_, err = svc.CreateAccountOrganization(ctx, creatorSession, "req-reserved", false, identitybiz.CreateAccountOrganizationInput{
			Name: "Reserved Org", Slug: reserved,
		})
		requireIdentityError(t, err, http.StatusBadRequest, "invalid_tenant_slug")
	}
	_, err = svc.CreateAccountOrganization(ctx, creatorSession, "req-bad-name", false, identitybiz.CreateAccountOrganizationInput{
		Name: "   ", Slug: "valid-slug",
	})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_tenant_name")

	// The operator path must reject new reservations while legacy rows remain valid.
	_, err = svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "docs", Name: "Docs", OwnerLogin: "docs-owner", OwnerName: "Docs Owner",
	})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_tenant_slug")
	execIdentity(t, ctx, db, `INSERT INTO tenants (id, name, slug) VALUES ('legacy-docs', 'Docs', 'docs')`)
	tenantID, err := svc.TenantBySlug(ctx, "docs")
	mustIdentity(t, err)
	if tenantID != "legacy-docs" {
		t.Fatalf("legacy tenant id = %q", tenantID)
	}

	// Creator limit of 3 organizations per personal account.
	_, err = svc.CreateAccountOrganization(ctx, creatorSession, "req-org-2", false, identitybiz.CreateAccountOrganizationInput{
		Name: "Beta Studio", Slug: "beta-studio",
	})
	mustIdentity(t, err)
	_, err = svc.CreateAccountOrganization(ctx, creatorSession, "req-org-3", false, identitybiz.CreateAccountOrganizationInput{
		Name: "Gamma Studio", Slug: "gamma-studio",
	})
	mustIdentity(t, err)
	_, err = svc.CreateAccountOrganization(ctx, creatorSession, "req-org-4", false, identitybiz.CreateAccountOrganizationInput{
		Name: "Delta Studio", Slug: "delta-studio",
	})
	requireIdentityError(t, err, http.StatusConflict, "organization_limit_reached")

	// Parallel requests at the 3-organization limit serialize under the user row lock.
	raceUserID, raceSession := newAccountSession("Race Creator", "race.creator@example.test")
	for i := range 2 {
		_, err = svc.CreateAccountOrganization(ctx, raceSession, fmt.Sprintf("req-race-seed-%d", i), false, identitybiz.CreateAccountOrganizationInput{
			Name: fmt.Sprintf("Race Seed %d", i), Slug: fmt.Sprintf("race-seed-%d", i),
		})
		mustIdentity(t, err)
	}
	start := make(chan struct{})
	results := make(chan error, 3)
	for i := range 3 {
		go func(idx int) {
			<-start
			_, err := svc.CreateAccountOrganization(ctx, raceSession, fmt.Sprintf("req-race-%d", idx), false, identitybiz.CreateAccountOrganizationInput{
				Name: fmt.Sprintf("Race Final %d", idx), Slug: fmt.Sprintf("race-final-%d", idx),
			})
			results <- err
		}(i)
	}
	close(start)
	var okCount, limitCount int
	for range 3 {
		err := <-results
		if err == nil {
			okCount++
		} else if errs.HasCode(err, "organization_limit_reached") {
			limitCount++
		} else {
			t.Fatalf("unexpected parallel org creation error: %v", err)
		}
	}
	var raceTotal int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenants WHERE created_by_user_id=$1`, raceUserID).Scan(&raceTotal))
	if okCount != 1 || limitCount != 2 || raceTotal != 3 {
		t.Fatalf("parallel limit ok=%d limit=%d total=%d, want 1, 2, 3", okCount, limitCount, raceTotal)
	}

	// Platform admin bypasses organization_creation_disabled and the 3-org limit.
	adminCreated, err := svc.CreatePlatformAdmin(ctx, "org.platform.admin@example.test", "Platform Admin")
	mustIdentity(t, err)
	adminSession, err := svc.CompleteAccountPasswordSetup(ctx, adminCreated.Setup.Token, "platform org admin password 123")
	mustIdentity(t, err)
	_, err = svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-disable-org-create", identitybiz.PlatformSettings{
		RegistrationOpen:     true,
		OrganizationCreation: identitybiz.OrganizationCreationPlatformAdmin,
		AllowedMethods:       []string{"password", "code", "sso"},
		Revision:             0,
	})
	mustIdentity(t, err)

	_, otherSession := newAccountSession("Blocked Creator", "blocked.creator@example.test")
	_, err = svc.CreateAccountOrganization(ctx, otherSession, "req-blocked", false, identitybiz.CreateAccountOrganizationInput{
		Name: "Blocked Org", Slug: "blocked-org",
	})
	requireIdentityError(t, err, http.StatusForbidden, "organization_creation_disabled")

	for i := range 4 {
		_, err = svc.CreateAccountOrganization(ctx, adminSession.Token, fmt.Sprintf("req-admin-org-%d", i), false, identitybiz.CreateAccountOrganizationInput{
			Name: fmt.Sprintf("Admin Org %d", i), Slug: fmt.Sprintf("admin-org-%d", i),
		})
		mustIdentity(t, err)
	}

	// Managed accounts can never call CreateAccountOrganization.
	ownerSubject, err := authz.NewMemberSubject(first.TenantID, first.MemberID)
	mustIdentity(t, err)
	managed, err := svc.CreateTenantMember(ctx, ownerSubject, "req-managed", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Managed User", Login: "managed-creator",
	})
	mustIdentity(t, err)
	managedSetup, err := svc.IssuePasswordSetup(ctx, ownerSubject, managed.ID)
	mustIdentity(t, err)
	managedSession, err := svc.CompleteMemberPasswordSetup(ctx, first.TenantID, managedSetup.Token, "managed creator password 123")
	mustIdentity(t, err)
	_, err = svc.CreateAccountOrganization(ctx, managedSession.Token, "req-managed-create", false, identitybiz.CreateAccountOrganizationInput{
		Name: "Managed Org", Slug: "managed-org",
	})
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_account_session")
}

func TestAccountOrganizationSingleAddressModeOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db))

	adminCreated, err := svc.CreatePlatformAdmin(ctx, "single.admin@example.test", "Single Admin")
	mustIdentity(t, err)
	adminSession, err := svc.CompleteAccountPasswordSetup(ctx, adminCreated.Setup.Token, "single admin password 123")
	mustIdentity(t, err)

	normalUser := seedPersonalTestAccount(t, ctx, db, "Single User", "")
	mustIdentity(t, svc.SetAccountContact(ctx, normalUser, "email", "single.user@example.test"))
	normalSetup, err := svc.OperatorPersonalPasswordSetup(ctx, "email", "single.user@example.test")
	mustIdentity(t, err)
	normalSession, err := svc.CompleteAccountPasswordSetup(ctx, normalSetup.Token, "single user password 123")
	mustIdentity(t, err)

	// Single-address defaults forbid normal accounts from creating an organization.
	_, err = svc.CreateAccountOrganization(ctx, normalSession.Token, "req-single-denied", true, identitybiz.CreateAccountOrganizationInput{
		Name: "Denied Single", Slug: "denied-single",
	})
	requireIdentityError(t, err, http.StatusForbidden, "organization_creation_disabled")

	// Platform administrator can create the sole organization, and a second is refused with single_tenant_limit.
	sole, err := svc.CreateAccountOrganization(ctx, adminSession.Token, "req-single-1", true, identitybiz.CreateAccountOrganizationInput{
		Name: "Sole Org", Slug: "sole-org",
	})
	mustIdentity(t, err)
	if sole.Slug != "sole-org" {
		t.Fatalf("unexpected sole org: %+v", sole)
	}
	_, err = svc.CreateAccountOrganization(ctx, adminSession.Token, "req-single-2", true, identitybiz.CreateAccountOrganizationInput{
		Name: "Second Org", Slug: "second-org",
	})
	requireIdentityError(t, err, http.StatusConflict, "single_tenant_limit")
}
