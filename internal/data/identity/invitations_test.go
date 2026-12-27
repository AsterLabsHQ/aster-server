package identity_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

type stubInvitationRoles struct {
	check func(ctx context.Context, tx *sql.Tx, actor authz.Subject, grant identitybiz.InvitationRoleGrant) error
}

func (s stubInvitationRoles) AuthorizeInvitationRoleGrantTx(ctx context.Context, tx *sql.Tx, actor authz.Subject, grant identitybiz.InvitationRoleGrant) error {
	if s.check == nil {
		return nil
	}
	return s.check(ctx, tx, actor, grant)
}

func (stubInvitationRoles) QueueInvitationRolesTx(context.Context, *sql.Tx, identitybiz.AcceptedInvitationRoles) error {
	return nil
}

func invitationTokenFromLink(t *testing.T, rawLink string) string {
	t.Helper()
	parsed, err := url.Parse(rawLink)
	mustIdentity(t, err)
	if parsed.Path != "/invitations" || parsed.RawQuery != "" {
		t.Fatalf("invitation link must keep token in fragment: %q", rawLink)
	}
	params, err := url.ParseQuery(parsed.EscapedFragment())
	mustIdentity(t, err)
	token := params.Get("token")
	if !strings.HasPrefix(token, identity.InvitationTokenPrefix) {
		t.Fatalf("unexpected invitation token in %q", rawLink)
	}
	return token
}

func deliverInvitationMail(t *testing.T, ctx context.Context, svc *identity.Service, sender *captureMailSender) sentInvitationMail {
	t.Helper()
	worked, err := svc.DeliverNextIdentityMail(ctx, sender)
	mustIdentity(t, err)
	if !worked {
		t.Fatal("expected queued invitation mail to be delivered")
	}
	return sender.popInvitation(t)
}

func TestMemberInvitationsLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	tx := platformdb.NewTxManager(db)
	var denyRole bool
	authorizer := stubInvitationRoles{
		check: func(_ context.Context, _ *sql.Tx, _ authz.Subject, grant identitybiz.InvitationRoleGrant) error {
			if denyRole {
				return errs.Forbidden("project_admin_required", "需要项目管理员权限")
			}
			return nil
		},
	}
	svc := identity.NewService(tx,
		identity.WithSecrets(newTestSecrets(t)),
		identity.WithInvitationRoles(authorizer),
	)
	sender := &captureMailSender{}
	const accountOrigin = "https://account.example.test"

	org, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "invite-org", Name: "邀请测试组织", OwnerEmail: "owner@invite.example", OwnerName: "组织所有者",
	})
	mustIdentity(t, err)
	owner, err := authz.NewMemberSubject(org.TenantID, org.MemberID)
	mustIdentity(t, err)

	otherOrg, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "other-invite-org", Name: "其他组织", OwnerEmail: "other@invite.example", OwnerName: "其他所有者",
	})
	mustIdentity(t, err)
	otherOwner, err := authz.NewMemberSubject(otherOrg.TenantID, otherOrg.MemberID)
	mustIdentity(t, err)

	plainMember, err := svc.CreateTenantMember(ctx, owner, "non-admin", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "普通成员", Login: "plain-member",
	})
	mustIdentity(t, err)
	nonAdmin, err := authz.NewMemberSubject(org.TenantID, plainMember.ID)
	mustIdentity(t, err)

	// Non-administrators are refused across all admin invitation endpoints.
	_, err = svc.TenantInvitations(ctx, nonAdmin, identitybiz.TenantInvitationListQuery{})
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = svc.CreateTenantInvitations(ctx, nonAdmin, "req-1", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"alice@example.test"},
	})
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")

	// Identity validates targets before consulting the role authority.
	denyRole = true
	for _, test := range []struct {
		grants []identitybiz.InvitationRoleGrant
		code   string
	}{
		{[]identitybiz.InvitationRoleGrant{{SpaceID: "a", ProjectID: "b", Role: "reviewer"}}, "invalid_invitation_role_grant"},
		{[]identitybiz.InvitationRoleGrant{{SpaceID: "a", Role: "  "}}, "invalid_invitation_role_grant"},
		{[]identitybiz.InvitationRoleGrant{{ProjectID: "b"}}, "invalid_invitation_role_grant"},
		{[]identitybiz.InvitationRoleGrant{{ProjectID: "bad id", Role: "reviewer"}}, "invalid_invitation_role_grant"},
		{[]identitybiz.InvitationRoleGrant{{SpaceID: "a", Role: "reviewer"}, {SpaceID: " a ", Role: "viewer"}}, "invalid_invitation_role_grants"},
	} {
		_, err = svc.CreateTenantInvitations(ctx, owner, "req-invalid-target", accountOrigin, identitybiz.CreateTenantInvitationsInput{
			Targets: []string{"alice@example.test"}, RoleGrants: test.grants,
		})
		requireIdentityError(t, err, http.StatusBadRequest, test.code)
	}
	// Only the collaborator decides which roles the inviter can grant.
	_, err = svc.CreateTenantInvitations(ctx, owner, "req-deny-role", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets:    []string{"alice@example.test"},
		RoleGrants: []identitybiz.InvitationRoleGrant{{ProjectID: "proj-1", Role: "reviewer"}},
	})
	requireIdentityError(t, err, http.StatusForbidden, "project_admin_required")
	if messageCount(t, ctx, db) != 0 {
		t.Fatal("denied role grant queued invitation mail")
	}
	denyRole = false

	// Create, deliver mail, and inspect anonymously without sign-in.
	created, err := svc.CreateTenantInvitations(ctx, owner, "req-create", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets:    []string{"Alice@Example.Test", "bob@example.test", "carol@example.test"},
		RoleGrants: []identitybiz.InvitationRoleGrant{{SpaceID: "space-1", Role: " reviewer "}},
	})
	mustIdentity(t, err)
	if len(created) != 3 || created[0].Target != "alice@example.test" || created[0].Status != identitybiz.InvitationStatusPending ||
		len(created[0].RoleGrants) != 1 || created[0].RoleGrants[0].Role != "reviewer" ||
		created[0].InvitedBy.ID != owner.MemberID() || created[0].InvitedBy.Name != "组织所有者" {
		t.Fatalf("unexpected created invitations: %+v", created)
	}
	aliceMail := deliverInvitationMail(t, ctx, svc, sender)
	bobMail := deliverInvitationMail(t, ctx, svc, sender)
	carolMail := deliverInvitationMail(t, ctx, svc, sender)
	if aliceMail.organizationName != "邀请测试组织" || aliceMail.inviterName != "组织所有者" {
		t.Fatalf("unexpected invitation mail metadata: %+v", aliceMail)
	}
	aliceToken := invitationTokenFromLink(t, aliceMail.link)
	_ = invitationTokenFromLink(t, bobMail.link)
	carolToken := invitationTokenFromLink(t, carolMail.link)

	inspected, err := svc.InspectInvitation(ctx, aliceToken)
	mustIdentity(t, err)
	if inspected.Organization.Name != "邀请测试组织" || inspected.Target != "a***@example.test" || !inspected.ExpiresAt.Equal(created[0].ExpiresAt) {
		t.Fatalf("unexpected inspection result: %+v", inspected)
	}
	_, err = svc.InspectInvitation(ctx, "ones_invite_invalid")
	requireIdentityError(t, err, http.StatusNotFound, "invalid_invitation")

	// List newest first with keyset cursor pagination, isolated by organization.
	page1, err := svc.TenantInvitations(ctx, owner, identitybiz.TenantInvitationListQuery{Limit: 2})
	mustIdentity(t, err)
	if len(page1.Items) != 2 || page1.NextCursor == "" {
		t.Fatalf("unexpected first page: %+v", page1)
	}
	page2, err := svc.TenantInvitations(ctx, owner, identitybiz.TenantInvitationListQuery{Limit: 2, Cursor: page1.NextCursor})
	mustIdentity(t, err)
	if len(page2.Items) != 1 || page2.NextCursor != "" {
		t.Fatalf("unexpected second page: %+v", page2)
	}
	// Another organization cannot see our invitations or reuse our cursor.
	otherPage, err := svc.TenantInvitations(ctx, otherOwner, identitybiz.TenantInvitationListQuery{})
	mustIdentity(t, err)
	if len(otherPage.Items) != 0 {
		t.Fatalf("other org saw foreign invitations: %+v", otherPage.Items)
	}
	_, err = svc.TenantInvitations(ctx, otherOwner, identitybiz.TenantInvitationListQuery{Cursor: page1.NextCursor})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = svc.ResendTenantInvitation(ctx, otherOwner, "cross-resend", accountOrigin, created[0].ID)
	requireIdentityError(t, err, http.StatusNotFound, "invitation_not_found")
	requireIdentityError(t, svc.RevokeTenantInvitation(ctx, otherOwner, "cross-revoke", created[0].ID), http.StatusNotFound, "invitation_not_found")

	// Resend enforces 60s cooldown; after 60s it rotates the link and invalidates the old link.
	_, err = svc.ResendTenantInvitation(ctx, owner, "req-resend-early", accountOrigin, created[0].ID)
	requireIdentityError(t, err, http.StatusTooManyRequests, "invitation_resend_rate_limited")
	execIdentity(t, ctx, db, `UPDATE tenant_invitations SET expires_at=expires_at-interval '61 seconds' WHERE (tenant_id,id)=($1,$2)`, org.TenantID, created[0].ID)
	resent, err := svc.ResendTenantInvitation(ctx, owner, "req-resend", accountOrigin, created[0].ID)
	mustIdentity(t, err)
	if !resent.ExpiresAt.After(created[0].ExpiresAt) {
		t.Fatalf("resend did not extend expiry: before=%v after=%v", created[0].ExpiresAt, resent.ExpiresAt)
	}
	resentMail := deliverInvitationMail(t, ctx, svc, sender)
	newAliceToken := invitationTokenFromLink(t, resentMail.link)
	_, err = svc.InspectInvitation(ctx, aliceToken)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_invitation")
	if _, err := svc.InspectInvitation(ctx, newAliceToken); err != nil {
		t.Fatalf("new resent link did not inspect: %v", err)
	}

	// Revoke closes an open invitation; old link becomes invalid and repeat revoke/resend fail.
	mustIdentity(t, svc.RevokeTenantInvitation(ctx, owner, "req-revoke", created[2].ID))
	_, err = svc.InspectInvitation(ctx, carolToken)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_invitation")
	requireIdentityError(t, svc.RevokeTenantInvitation(ctx, owner, "req-revoke-again", created[2].ID), http.StatusConflict, "invitation_not_open")
	_, err = svc.ResendTenantInvitation(ctx, owner, "req-resend-revoked", accountOrigin, created[2].ID)
	requireIdentityError(t, err, http.StatusConflict, "invitation_not_open")
	requireIdentityError(t, svc.RevokeTenantInvitation(ctx, nonAdmin, "non-admin-revoke", created[0].ID), http.StatusForbidden, "tenant_admin_required")

	// Existing member and open invitation conflicts name the offending address.
	_, err = svc.CreateTenantInvitations(ctx, owner, "req-existing", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"fresh@example.test", "owner@invite.example"},
	})
	requireIdentityError(t, err, http.StatusConflict, "already_tenant_member")
	if !strings.Contains(err.Error(), "owner@invite.example") {
		t.Fatalf("already_tenant_member error did not name address: %v", err)
	}
	_, err = svc.CreateTenantInvitations(ctx, owner, "req-pending", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"fresh@example.test", "bob@example.test"},
	})
	requireIdentityError(t, err, http.StatusConflict, "invitation_pending")

	// Expired invitation reports expired status and is replaced when invited again.
	execIdentity(t, ctx, db, `UPDATE tenant_invitations
		SET created_at=statement_timestamp()-interval '8 days', expires_at=statement_timestamp()-interval '1 day'
		WHERE (tenant_id,id)=($1,$2)`, org.TenantID, created[1].ID)
	replaced, err := svc.CreateTenantInvitations(ctx, owner, "req-replace-expired", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"bob@example.test"},
	})
	mustIdentity(t, err)
	if len(replaced) != 1 || replaced[0].ID == created[1].ID {
		t.Fatalf("expired invitation was not replaced cleanly: %+v", replaced)
	}
	deliverInvitationMail(t, ctx, svc, sender)

	// All or nothing for 50 addresses: 49 valid + 1 existing member creates nothing; 50 valid creates all 50.
	batchWithMember := make([]string, 0, 50)
	for i := range 49 {
		batchWithMember = append(batchWithMember, fmt.Sprintf("bulk-fail-%02d@example.test", i))
	}
	batchWithMember = append(batchWithMember, "owner@invite.example")
	_, err = svc.CreateTenantInvitations(ctx, owner, "req-50-fail", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: batchWithMember,
	})
	requireIdentityError(t, err, http.StatusConflict, "already_tenant_member")
	var failCreated int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_invitations WHERE tenant_id=$1 AND target LIKE 'bulk-fail-%'`, org.TenantID).Scan(&failCreated))
	if failCreated != 0 || messageCount(t, ctx, db) != 0 {
		t.Fatalf("all-or-nothing violated: rows=%d messages=%d", failCreated, messageCount(t, ctx, db))
	}

	batch50 := make([]string, 0, 50)
	for i := range 50 {
		batch50 = append(batch50, fmt.Sprintf("bulk-ok-%02d@example.test", i))
	}
	created50, err := svc.CreateTenantInvitations(ctx, owner, "req-50-ok", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: batch50,
	})
	mustIdentity(t, err)
	if len(created50) != 50 {
		t.Fatalf("created %d invitations, want 50", len(created50))
	}
	// Daily organization cap of 200 mails refuses excess batches atomically.
	for round := range 2 {
		batch := make([]string, 0, 50)
		for i := range 50 {
			batch = append(batch, fmt.Sprintf("cap-%d-%02d@example.test", round, i))
		}
		_, err := svc.CreateTenantInvitations(ctx, owner, fmt.Sprintf("req-cap-%d", round), accountOrigin, identitybiz.CreateTenantInvitationsInput{
			Targets: batch,
		})
		mustIdentity(t, err)
	}
	// 3 + 1 (resend) + 1 (replace) + 50 + 100 = 155 sent so far; another 50 exceeds 200.
	overflow := make([]string, 0, 50)
	for i := range 50 {
		overflow = append(overflow, fmt.Sprintf("overflow-%02d@example.test", i))
	}
	_, err = svc.CreateTenantInvitations(ctx, owner, "req-cap-overflow", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: overflow,
	})
	requireIdentityError(t, err, http.StatusTooManyRequests, "invitation_rate_limited")
}

func TestMemberInvitationAcceptBoundariesOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db), identity.WithSecrets(newTestSecrets(t)))
	const accountOrigin = "https://account.example.test"

	org, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "accept-org", Name: "接收组织", OwnerEmail: "owner@accept.example", OwnerName: "组织主",
	})
	mustIdentity(t, err)
	owner, err := authz.NewMemberSubject(org.TenantID, org.MemberID)
	mustIdentity(t, err)
	ownerAccount, err := svc.CompleteAccountPasswordSetup(ctx, org.Setup.Token, "owner strong password 123")
	mustIdentity(t, err)
	ownerSession, err := svc.PasswordLogin(ctx, org.TenantID, identitybiz.PasswordLoginInput{
		Login: "owner@accept.example", Password: "owner strong password 123",
	})
	mustIdentity(t, err)
	_ = ownerAccount

	otherOrg, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "accept-other", Name: "另一组织", OwnerEmail: "other@accept.example", OwnerName: "其他主",
	})
	mustIdentity(t, err)
	otherOwner, err := authz.NewMemberSubject(otherOrg.TenantID, otherOrg.MemberID)
	mustIdentity(t, err)

	// Helper to create a personal account with a verified email and an active account session.
	newPersonalSession := func(name, email string) (string, string) {
		t.Helper()
		userID := seedPersonalTestAccount(t, ctx, db, name, "")
		mustIdentity(t, svc.SetAccountContact(ctx, userID, "email", email))
		setup, err := svc.OperatorPersonalPasswordSetup(ctx, "email", email)
		mustIdentity(t, err)
		cred, err := svc.CompleteAccountPasswordSetup(ctx, setup.Token, "personal account password 123")
		mustIdentity(t, err)
		return userID.String(), cred.Token
	}

	_, aliceSession := newPersonalSession("Alice", "alice@accept.example")
	_, wrongSession := newPersonalSession("Wrong", "wrong@accept.example")
	_, raceSession := newPersonalSession("Race", "race@accept.example")
	disabledUserID, disabledSession := newPersonalSession("Disabled", "disabled-primary@accept.example")
	disabledMemberID := attachPersonalTestMember(t, ctx, db, org.TenantID, mustParseUUID(t, disabledUserID))
	execIdentity(t, ctx, db, `UPDATE tenant_members SET disabled_at=statement_timestamp() WHERE (tenant_id,id)=($1,$2)`, org.TenantID, disabledMemberID)

	// Create invitations in both organizations before attaching disabled-second to the disabled member's account.
	invitations, err := svc.CreateTenantInvitations(ctx, owner, "req-accept-setup", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"alice@accept.example", "race@accept.example", "expired@accept.example", "revoked@accept.example", "decline@accept.example", "disabled-second@accept.example"},
	})
	mustIdentity(t, err)
	mustIdentity(t, svc.SetAccountContact(ctx, mustParseUUID(t, disabledUserID), "email", "disabled-second@accept.example"))
	_, err = svc.CreateTenantInvitations(ctx, otherOwner, "req-other-org", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"other-person@accept.example"},
	})
	mustIdentity(t, err)

	// Alice sees only open invitations for her verified contacts, never other orgs' unrelated invitations.
	listed, err := svc.AccountInvitations(ctx, aliceSession)
	mustIdentity(t, err)
	if len(listed) != 1 || listed[0].ID != invitations[0].ID || listed[0].Organization.ID != org.TenantID ||
		listed[0].Organization.Name != "接收组织" || listed[0].InviterName != "组织主" {
		t.Fatalf("unexpected account invitations: %+v", listed)
	}

	// Wrong contact / other account is refused with 403 invitation_contact_required.
	_, err = svc.AcceptAccountInvitation(ctx, wrongSession, "req-wrong", invitations[0].ID)
	requireIdentityError(t, err, http.StatusForbidden, "invitation_contact_required")

	// Managed accounts cannot accept (only personal account sessions are accepted).
	managedMember, err := svc.CreateTenantMember(ctx, owner, "req-managed", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Managed", Login: "managed-invitee",
	})
	mustIdentity(t, err)
	managedSetup, err := svc.IssuePasswordSetup(ctx, owner, managedMember.ID)
	mustIdentity(t, err)
	managedSess, err := svc.CompleteMemberPasswordSetup(ctx, org.TenantID, managedSetup.Token, "managed member password 123")
	mustIdentity(t, err)
	_, err = svc.AcceptAccountInvitation(ctx, managedSess.Token, "req-managed-accept", invitations[0].ID)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_account_session")

	// Accept with the right verified contact succeeds under invite_only and writes both audit events.
	accepted, err := svc.AcceptAccountInvitation(ctx, aliceSession, "req-accept-alice", invitations[0].ID)
	mustIdentity(t, err)
	if accepted.TenantID != org.TenantID || accepted.MemberID == "" {
		t.Fatalf("unexpected accept result: %+v", accepted)
	}
	var memberAuditCount, identityAuditCount int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_member_audit_events
		WHERE tenant_id=$1 AND member_id=$2 AND request_id='req-accept-alice' AND action='provisioned'`,
		org.TenantID, accepted.MemberID).Scan(&memberAuditCount))
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM identity_audit_events
		WHERE tenant_id=$1 AND actor_member_id=$2 AND request_id='req-accept-alice' AND action='invitation_accepted'`,
		org.TenantID, accepted.MemberID).Scan(&identityAuditCount))
	if memberAuditCount != 1 || identityAuditCount != 1 {
		t.Fatalf("audit counts member=%d identity=%d, want 1 and 1", memberAuditCount, identityAuditCount)
	}
	var masked, readable int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE details->>'target'='a***@accept.example'),
		count(*) FILTER (WHERE details::text LIKE '%alice@%')
		FROM identity_audit_events WHERE tenant_id=$1 AND details->>'invitationId'=$2`,
		org.TenantID, invitations[0].ID).Scan(&masked, &readable))
	if masked != 2 || readable != 0 {
		t.Fatalf("invitation audit has %d masked and %d readable addresses, want 2 and 0", masked, readable)
	}

	// Active member accepting a second invitation via another verified email gets 409 already_tenant_member.
	var aliceUserID string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT user_id::text FROM tenant_members WHERE (tenant_id,id)=($1,$2)`, org.TenantID, accepted.MemberID).Scan(&aliceUserID))
	mustIdentity(t, svc.SetAccountContact(ctx, mustParseUUID(t, aliceUserID), "email", "alice-alias@accept.example"))
	// Also switch organization sign-in policy to sso join mode to verify invitations work in both modes.
	_, err = svc.UpdateSignInPolicy(ctx, owner, "req-sso-policy", ownerSession.Token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinSSO, SessionHours: 168, ExpectedRevision: 0,
	})
	mustIdentity(t, err)
	aliasInv, err := svc.CreateTenantInvitations(ctx, owner, "req-alias", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"sso-guest@accept.example"},
	})
	mustIdentity(t, err)
	_, ssoGuestSession := newPersonalSession("SSO Guest", "sso-guest@accept.example")
	if _, err := svc.AcceptAccountInvitation(ctx, ssoGuestSession, "req-sso-accept", aliasInv[0].ID); err != nil {
		t.Fatalf("invitation accept should succeed under sso join mode: %v", err)
	}

	// Seed an invitation to alice-alias directly to test active-member accept conflict.
	execIdentity(t, ctx, db, `DELETE FROM account_contacts WHERE normalized_value='alice-alias@accept.example'`)
	dupInv, err := svc.CreateTenantInvitations(ctx, owner, "req-dup", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"alice-alias@accept.example"},
	})
	mustIdentity(t, err)
	mustIdentity(t, svc.SetAccountContact(ctx, mustParseUUID(t, aliceUserID), "email", "alice-alias@accept.example"))
	_, err = svc.AcceptAccountInvitation(ctx, aliceSession, "req-already-member", dupInv[0].ID)
	requireIdentityError(t, err, http.StatusConflict, "already_tenant_member")

	// Disabled member stays disabled and gets 403 member_identity_not_bound.
	// Remove primary contact match during invite creation was unnecessary because invite was for disabled-second;
	// verify disabled member cannot accept and disabled_at stays set.
	_, err = svc.AcceptAccountInvitation(ctx, disabledSession, "req-disabled", invitations[5].ID)
	requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
	var stillDisabled bool
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT disabled_at IS NOT NULL FROM tenant_members WHERE (tenant_id,id)=($1,$2)`, org.TenantID, disabledMemberID).Scan(&stillDisabled))
	if !stillDisabled {
		t.Fatal("disabled member was re-enabled by invitation")
	}

	// Accept twice in parallel: exactly one succeeds and creates one member.
	results := make(chan error, 2)
	start := make(chan struct{})
	for i := range 2 {
		go func(idx int) {
			<-start
			_, err := svc.AcceptAccountInvitation(ctx, raceSession, fmt.Sprintf("req-race-%d", idx), invitations[1].ID)
			results <- err
		}(i)
	}
	close(start)
	var okCount, invalidCount int
	for range 2 {
		err := <-results
		if err == nil {
			okCount++
		} else if errs.HasCode(err, "invalid_invitation") {
			invalidCount++
		} else {
			t.Fatalf("unexpected parallel accept error: %v", err)
		}
	}
	if okCount != 1 || invalidCount != 1 {
		t.Fatalf("parallel accept ok=%d invalid=%d, want 1 and 1", okCount, invalidCount)
	}
	var raceMembers int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_members m
		JOIN account_contacts c ON c.user_id=m.user_id
		WHERE m.tenant_id=$1 AND c.normalized_value='race@accept.example'`, org.TenantID).Scan(&raceMembers))
	if raceMembers != 1 {
		t.Fatalf("parallel accept created %d members, want 1", raceMembers)
	}

	// Expired and revoked invitations fail with invalid_invitation.
	_, expiredSession := newPersonalSession("Expired", "expired@accept.example")
	execIdentity(t, ctx, db, `UPDATE tenant_invitations
		SET created_at=statement_timestamp()-interval '8 days', expires_at=statement_timestamp()-interval '1 minute'
		WHERE (tenant_id,id)=($1,$2)`, org.TenantID, invitations[2].ID)
	_, err = svc.AcceptAccountInvitation(ctx, expiredSession, "req-expired", invitations[2].ID)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_invitation")

	_, revokedSession := newPersonalSession("Revoked", "revoked@accept.example")
	mustIdentity(t, svc.RevokeTenantInvitation(ctx, owner, "req-revoke-test", invitations[3].ID))
	_, err = svc.AcceptAccountInvitation(ctx, revokedSession, "req-revoked", invitations[3].ID)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_invitation")

	// Decline closes the invitation.
	_, declineSession := newPersonalSession("Decline", "decline@accept.example")
	mustIdentity(t, svc.DeclineAccountInvitation(ctx, declineSession, "req-decline", invitations[4].ID))
	_, err = svc.AcceptAccountInvitation(ctx, declineSession, "req-after-decline", invitations[4].ID)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_invitation")

	// Inviter demoted after issuing an invitation invalidates it.
	_, err = svc.SetTenantMemberRole(ctx, owner, "req-promote-admin", accepted.MemberID, "admin", ownerSession.Token)
	mustIdentity(t, err)
	promotedAdmin, err := authz.NewMemberSubject(org.TenantID, accepted.MemberID)
	mustIdentity(t, err)
	demotedInv, err := svc.CreateTenantInvitations(ctx, promotedAdmin, "req-demote-inv", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"demoted-target@accept.example"},
	})
	mustIdentity(t, err)
	_, demotedTargetSession := newPersonalSession("DemotedTarget", "demoted-target@accept.example")
	_, err = svc.SetTenantMemberRole(ctx, owner, "req-demote-admin", accepted.MemberID, "member", ownerSession.Token)
	mustIdentity(t, err)
	_, err = svc.AcceptAccountInvitation(ctx, demotedTargetSession, "req-accept-demoted", demotedInv[0].ID)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_invitation")

	// 90-day cleanup removes closed/expired invitations past 90 days while retaining recent and open rows.
	execIdentity(t, ctx, db, `UPDATE tenant_invitations
		SET created_at=statement_timestamp()-interval '100 days',
			expires_at=statement_timestamp()-interval '93 days',
			revoked_at=statement_timestamp()-interval '95 days'
		WHERE (tenant_id,id)=($1,$2)`, org.TenantID, invitations[3].ID)
	cleaned, err := svc.CleanupExpiredMemberSessions(ctx)
	mustIdentity(t, err)
	if cleaned < 1 {
		t.Fatalf("expected cleanup to remove 90-day-old revoked invitation, removed %d", cleaned)
	}
	var stillPresent bool
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_invitations WHERE (tenant_id,id)=($1,$2))`,
		org.TenantID, invitations[3].ID).Scan(&stillPresent))
	if stillPresent {
		t.Fatal("90-day-old revoked invitation was not cleaned up")
	}
}

func mustParseUUID(t *testing.T, raw string) uuid.UUID {
	t.Helper()
	parsed, err := uuid.Parse(raw)
	mustIdentity(t, err)
	return parsed
}
