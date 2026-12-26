package identity_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func TestMembersEndTheirOtherSessionsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db))
	const email, password = "devices@example.test", "several devices password"
	created, err := svc.CreateTenant(ctx, identity.CreateTenantInput{Slug: "devices", Name: "Devices", OwnerName: "Owner", OwnerEmail: email})
	mustIdentity(t, err)
	elsewhere, err := svc.CreateTenant(ctx, identity.CreateTenantInput{Slug: "elsewhere", Name: "Elsewhere", OwnerName: "Owner", OwnerEmail: email})
	mustIdentity(t, err)
	_, err = svc.CompleteAccountPasswordSetup(ctx, created.Setup.Token, password)
	mustIdentity(t, err)
	actor, err := authz.NewMemberSubject(created.TenantID, created.MemberID)
	mustIdentity(t, err)
	signIn := func() (string, string) {
		t.Helper()
		account, member, err := svc.AccountPasswordLogin(ctx, created.TenantID, identitybiz.PasswordLoginInput{Login: email, Password: password})
		mustIdentity(t, err)
		return account.Token, member.Token
	}
	active := func(token string) []identitybiz.ActiveMemberSession {
		t.Helper()
		items, err := svc.ActiveMemberSessions(ctx, actor, token)
		mustIdentity(t, err)
		return items
	}
	hereAccount, here := signIn()
	phoneAccount, phone := signIn()
	laptopAccount, laptop := signIn()

	// The phone also opened another organization from its account session.
	start, err := svc.StartSignIn(ctx, elsewhere.TenantID)
	mustIdentity(t, err)
	ticket, _, err := svc.IssueSignInTicket(ctx, phoneAccount, identitybiz.SignInTicketInput{State: start.State})
	mustIdentity(t, err)
	phoneElsewhere, err := svc.RedeemSignInTicket(ctx, elsewhere.TenantID, start.State, ticket, start.BrowserToken, "req-redeem")
	mustIdentity(t, err)

	items := active(here)
	if len(items) != 3 || !items[0].Current || items[1].Current || items[2].Current || items[0].Method != "password" {
		t.Fatalf("active sessions = %+v", items)
	}
	phoneID := active(phone)[0].ID

	err = svc.EndMemberSession(ctx, actor, here, items[0].ID)
	requireIdentityError(t, err, http.StatusConflict, "current_member_session")
	for _, id := range []string{"not-a-uuid", uuid.NewString()} {
		requireIdentityError(t, svc.EndMemberSession(ctx, actor, here, id), http.StatusNotFound, "member_session_not_found")
	}
	stranger, err := authz.NewMemberSubject(elsewhere.TenantID, elsewhere.MemberID)
	mustIdentity(t, err)
	err = svc.EndMemberSession(ctx, stranger, phoneElsewhere.Token, items[0].ID)
	requireIdentityError(t, err, http.StatusNotFound, "member_session_not_found")

	mustIdentity(t, svc.EndMemberSession(ctx, actor, here, phoneID))
	requireIdentityError(t, svc.EndMemberSession(ctx, actor, here, phoneID), http.StatusNotFound, "member_session_not_found")
	_, err = svc.ResolveMemberSession(ctx, created.TenantID, phone)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveAccountSession(ctx, phoneAccount)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_account_session")
	_, err = svc.ResolveMemberSession(ctx, elsewhere.TenantID, phoneElsewhere.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	if len(active(here)) != 2 {
		t.Fatal("ending one session changed the others")
	}

	requireIdentityError(t, svc.EndOtherMemberSessions(ctx, actor, phone), http.StatusUnauthorized, "invalid_member_session")
	mustIdentity(t, svc.EndOtherMemberSessions(ctx, actor, here))
	if items := active(here); len(items) != 1 || !items[0].Current {
		t.Fatalf("remaining sessions = %+v", items)
	}
	_, err = svc.ResolveMemberSession(ctx, created.TenantID, laptop)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveAccountSession(ctx, laptopAccount)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_account_session")
	_, err = svc.ResolveAccountSession(ctx, hereAccount)
	mustIdentity(t, err)
}
