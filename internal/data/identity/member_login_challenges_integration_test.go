package identity_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"testing"
	"time"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func TestAccountSessionsAndOrganizationTicketsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db))
	const email, password = "switcher@example.test", "cross organization test password"
	makeOrg := func(slug, owner string) identity.CreatedTenant {
		t.Helper()
		created, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
			Slug: slug, Name: slug, OwnerName: "Owner", OwnerEmail: owner,
		})
		mustIdentity(t, err)
		return created
	}
	first := makeOrg("first-org", email)
	second := makeOrg("second-org", email)
	other := makeOrg("no-membership", "unrelated@example.test")
	initial, err := svc.CompleteAccountPasswordSetup(ctx, first.Setup.Token, password)
	mustIdentity(t, err)
	input := identitybiz.PasswordLoginInput{Login: email, Password: password}
	standalone, err := svc.PasswordLogin(ctx, first.TenantID, input)
	mustIdentity(t, err)
	if standalone.MemberID != first.MemberID {
		t.Fatal("organization password sign-in selected the wrong membership")
	}
	_, err = svc.ResolveAccountSession(ctx, standalone.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_account_session")
	_, err = svc.ResolveMemberSession(ctx, first.TenantID, initial.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveMemberSession(ctx, second.TenantID, standalone.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	err = svc.RevokeMemberSession(ctx, second.TenantID, standalone.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveMemberSession(ctx, first.TenantID, standalone.Token)
	mustIdentity(t, err)

	account, coIssued, err := svc.AccountPasswordLogin(ctx, first.TenantID, input)
	mustIdentity(t, err)
	if coIssued == nil || coIssued.MemberID != first.MemberID || coIssued.ExpiresAt.After(account.ExpiresAt) {
		t.Fatalf("single-mode password login lacks its bounded member session: %+v", coIssued)
	}
	_, noMembership, err := svc.AccountPasswordLogin(ctx, other.TenantID, input)
	mustIdentity(t, err)
	if noMembership != nil {
		t.Fatal("account login granted membership in an unrelated organization")
	}
	orgs, err := svc.AccountOrganizations(ctx, account.Token)
	mustIdentity(t, err)
	if len(orgs) != 2 || orgs[0].Slug != "first-org" || orgs[1].Slug != "second-org" {
		t.Fatalf("incorrect account memberships: %+v", orgs)
	}

	makeTicket := func() (identitybiz.SignInAttempt, string) {
		t.Helper()
		start, err := svc.StartSignIn(ctx, second.TenantID)
		mustIdentity(t, err)
		ticket, org, err := svc.IssueSignInTicket(ctx, account.Token, identitybiz.SignInTicketInput{State: start.State})
		mustIdentity(t, err)
		if org.TenantID != second.TenantID {
			t.Fatal("ticket emitted the wrong host coordinate")
		}
		return start, ticket
	}
	notAllowed, err := svc.StartSignIn(ctx, other.TenantID)
	mustIdentity(t, err)
	_, _, err = svc.IssueSignInTicket(ctx, account.Token, identitybiz.SignInTicketInput{State: notAllowed.State})
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")

	start, ticket := makeTicket()
	_, _, err = svc.IssueSignInTicket(ctx, account.Token, identitybiz.SignInTicketInput{State: start.State})
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")
	mismatched, err := svc.StartSignIn(ctx, second.TenantID)
	mustIdentity(t, err)
	_, err = svc.RedeemSignInTicket(ctx, first.TenantID, start.State, ticket, start.BrowserToken, "req-redeem")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")
	_, err = svc.RedeemSignInTicket(ctx, second.TenantID, start.State, ticket, mismatched.BrowserToken, "req-redeem")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")
	_, err = svc.RedeemSignInTicket(ctx, second.TenantID, mismatched.State, ticket, start.BrowserToken, "req-redeem")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")

	type exchange struct {
		member identitybiz.MemberSessionCredential
		err    error
	}
	begin := make(chan struct{})
	result := make(chan exchange, 2)
	for range 2 {
		go func() {
			<-begin
			member, err := svc.RedeemSignInTicket(ctx, second.TenantID, start.State, ticket, start.BrowserToken, "req-redeem")
			result <- exchange{member, err}
		}()
	}
	close(begin)
	var redeemed identitybiz.MemberSessionCredential
	for range 2 {
		got := <-result
		if got.err != nil {
			requireIdentityError(t, got.err, http.StatusUnauthorized, "invalid_sign_in_ticket")
			continue
		}
		if redeemed.Token != "" || got.member.MemberID != second.MemberID || got.member.ExpiresAt.After(account.ExpiresAt) {
			t.Fatalf("invalid parallel exchange result: %+v", got.member)
		}
		redeemed = got.member
	}
	if redeemed.Token == "" {
		t.Fatal("neither exchange redeemed the bound ticket")
	}
	_, err = svc.RedeemSignInTicket(ctx, second.TenantID, start.State, ticket, start.BrowserToken, "req-redeem")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")

	expired, expiredTicket := makeTicket()
	digest := sha256.Sum256([]byte(expiredTicket))
	execIdentity(t, ctx, db, `UPDATE sign_in_tickets
		SET issued_at=statement_timestamp()-interval '61 seconds',expires_at=statement_timestamp()-interval '1 second'
		WHERE digest=$1`, digest[:])
	_, err = svc.RedeemSignInTicket(ctx, second.TenantID, expired.State, expiredTicket, expired.BrowserToken, "req-redeem")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")
	if cleaned, err := svc.CleanupExpiredMemberSessions(ctx); err != nil || cleaned != 1 {
		t.Fatalf("expired ticket cleanup count=%d, error=%v", cleaned, err)
	}
	_, _, err = svc.IssueSignInTicket(ctx, account.Token, identitybiz.SignInTicketInput{State: expired.State})
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")

	outstanding, outstandingTicket := makeTicket()
	mustIdentity(t, svc.RevokeAccountSession(ctx, account.Token))
	_, err = svc.RedeemSignInTicket(ctx, second.TenantID, outstanding.State, outstandingTicket, outstanding.BrowserToken, "req-redeem")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_sign_in_ticket")
	_, err = svc.ResolveMemberSession(ctx, first.TenantID, coIssued.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveMemberSession(ctx, second.TenantID, redeemed.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveMemberSession(ctx, first.TenantID, standalone.Token)
	mustIdentity(t, err)

	reset, err := svc.OperatorPersonalPasswordSetup(ctx, "email", email)
	mustIdentity(t, err)
	_, err = svc.CompleteAccountPasswordSetup(ctx, reset.Token, "operator replacement password")
	mustIdentity(t, err)
	_, err = svc.ResolveAccountSession(ctx, initial.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_account_session")
	_, err = svc.ResolveMemberSession(ctx, first.TenantID, standalone.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	var issued, completed int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE action='password_setup_issued'),
		count(*) FILTER (WHERE action='password_reset') FROM account_credential_audit_events WHERE user_id=$1`, initial.UserID).
		Scan(&issued, &completed))
	if issued != 2 || completed != 2 {
		t.Fatalf("personal reset audit not durable: issue=%d complete=%d", issued, completed)
	}
}
