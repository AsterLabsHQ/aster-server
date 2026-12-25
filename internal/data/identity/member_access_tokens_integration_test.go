package identity_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func TestIdentityMemberAccessTokenLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	conn := openIdentityTestDB(t, ctx)
	service := identity.NewService(platformdb.NewTxManager(conn))
	const tenantID, foreignTenant, adminID, personID, agentID = "identity-home", "identity-foreign", "admin", "person", "agent"
	seedIdentityTenant(t, ctx, conn, tenantID)
	seedIdentityTenant(t, ctx, conn, foreignTenant)
	admin := seedIdentityMember(t, ctx, conn, tenantID, adminID, true)
	person := seedIdentityMember(t, ctx, conn, tenantID, personID, false)
	foreign := seedIdentityMember(t, ctx, conn, foreignTenant, adminID, true)
	execIdentity(t, ctx, conn, `INSERT INTO tenant_members (tenant_id,id,name,kind) VALUES ($1,$2,$2,'agent')`, tenantID, agentID)
	agent, err := authz.NewMemberSubject(tenantID, agentID)
	mustIdentity(t, err)

	profile, err := service.Me(ctx, person)
	mustIdentity(t, err)
	if profile.ID != personID || profile.Name != personID {
		t.Fatalf("unexpected member profile: %+v", profile)
	}
	installation, err := authz.NewInstallationSubject(tenantID, "application", "installation")
	mustIdentity(t, err)
	_, err = service.Me(ctx, installation)
	requireIdentityError(t, err, http.StatusForbidden, "application_operation_forbidden")

	input := identitybiz.IssueMemberAccessTokenInput{Name: "  CLI access  "}
	_, err = service.IssueMemberAccessToken(ctx, admin, personID, input)
	requireIdentityError(t, err, http.StatusForbidden, "member_token_self_service_only")
	_, err = service.IssueMemberAccessToken(ctx, agent, agentID, input)
	requireIdentityError(t, err, http.StatusForbidden, "agent_token_admin_only")
	_, err = service.IssueMemberAccessToken(ctx, foreign, agentID, input)
	requireIdentityError(t, err, http.StatusNotFound, "tenant_member_not_found")

	humanToken, err := service.IssueMemberAccessToken(ctx, person, personID, input)
	mustIdentity(t, err)
	if _, err := platformid.ParseUUIDv7(humanToken.ID); err != nil {
		t.Fatalf("expected a UUIDv7 token ID: %v", err)
	}
	if humanToken.Name != "CLI access" || humanToken.IssuedBy != personID || humanToken.ExpiresAt != nil ||
		!strings.HasPrefix(humanToken.Token, identitybiz.MemberAccessTokenPrefix) {
		t.Fatalf("unexpected issued token record: %+v", humanToken.MemberAccessToken)
	}
	days := 1
	agentToken, err := service.IssueMemberAccessToken(ctx, admin, agentID, identitybiz.IssueMemberAccessTokenInput{
		Name: "worker", ExpiresInDays: &days,
	})
	mustIdentity(t, err)
	if agentToken.IssuedBy != adminID || agentToken.ExpiresAt == nil || !agentToken.ExpiresAt.After(agentToken.CreatedAt) {
		t.Fatalf("unexpected agent token record: %+v", agentToken.MemberAccessToken)
	}
	_, err = service.ResolveMemberAccessToken(ctx, foreignTenant, agentToken.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_access_token")
	untouched, err := service.MemberAccessTokens(ctx, agent, agentID)
	mustIdentity(t, err)
	if len(untouched) != 1 || untouched[0].LastUsedAt != nil {
		t.Fatalf("wrong-tenant token attempt changed last used: %+v", untouched)
	}
	subject, err := service.ResolveMemberAccessToken(ctx, tenantID, agentToken.Token)
	mustIdentity(t, err)
	if subject != agent {
		t.Fatalf("agent token resolved to %+v", subject)
	}
	agentTokens, err := service.MemberAccessTokens(ctx, agent, agentID)
	mustIdentity(t, err)
	if len(agentTokens) != 1 || agentTokens[0].ID != agentToken.ID || agentTokens[0].LastUsedAt == nil {
		t.Fatalf("expected agent token last activity, got %+v", agentTokens)
	}

	execIdentity(t, ctx, conn, `UPDATE tenant_members SET disabled_at=clock_timestamp() WHERE (tenant_id,id)=($1,$2)`, tenantID, agentID)
	_, err = service.Me(ctx, agent)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = service.ResolveMemberAccessToken(ctx, tenantID, agentToken.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_access_token")
	execIdentity(t, ctx, conn, `UPDATE tenant_members SET disabled_at=NULL WHERE (tenant_id,id)=($1,$2)`, tenantID, agentID)
	_, err = service.ResolveMemberAccessToken(ctx, tenantID, agentToken.Token)
	mustIdentity(t, err)
	err = service.RevokeMemberAccessToken(ctx, admin, agentID, humanToken.ID)
	requireIdentityError(t, err, http.StatusNotFound, "member_access_token_not_found")
	mustIdentity(t, service.RevokeMemberAccessToken(ctx, admin, agentID, agentToken.ID))
	_, err = service.ResolveMemberAccessToken(ctx, tenantID, agentToken.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_access_token")

	_, err = service.ResolveMemberAccessToken(ctx, tenantID, humanToken.Token)
	mustIdentity(t, err)
	execIdentity(t, ctx, conn, `UPDATE users SET status='suspended', suspended_at=clock_timestamp()
		WHERE id=(SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2))`, tenantID, personID)
	_, err = service.ResolveMemberAccessToken(ctx, tenantID, humanToken.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_access_token")
	humanTokens, err := service.MemberAccessTokens(ctx, admin, personID)
	mustIdentity(t, err)
	if len(humanTokens) != 1 || humanTokens[0].RevokedAt == nil {
		t.Fatalf("expected the suspension trigger to revoke the token, got %+v", humanTokens)
	}

	const adminEmail = "access-token-admin@example.test"
	execIdentity(t, ctx, conn, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
		SELECT user_id,'email',$3,statement_timestamp() FROM tenant_members WHERE (tenant_id,id)=($1,$2)`,
		tenantID, adminID, adminEmail)
	firstGrant, err := service.CreatePlatformAdmin(ctx, adminEmail, "Platform administrator")
	mustIdentity(t, err)
	secondGrant, err := service.CreatePlatformAdmin(ctx, adminEmail, "Platform administrator")
	mustIdentity(t, err)
	if firstGrant.UserID != secondGrant.UserID {
		t.Fatal("granting platform authority changed the personal account")
	}
	var grantCount int
	mustIdentity(t, conn.QueryRowContext(ctx, `SELECT count(*) FROM platform_admins pa
		JOIN tenant_members m ON m.user_id=pa.user_id WHERE (m.tenant_id,m.id)=($1,$2)`, tenantID, adminID).Scan(&grantCount))
	if grantCount != 1 {
		t.Fatalf("expected a single platform administrator grant, got %d", grantCount)
	}
}

func TestMemberAccessTokenLimitsAndEnforcedSSOOnPostgres(t *testing.T) {
	w := newConnectionWorld(t)
	tenant := w.owner.TenantID()
	conn := w.active(w.owner, w.token)

	// Provision a regular human member and an agent member.
	human, err := w.svc.CreateTenantMember(w.ctx, w.owner, "m-human", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Human", Login: "pat-human",
	})
	mustIdentity(t, err)
	humanSubj, err := authz.NewMemberSubject(tenant, human.ID)
	mustIdentity(t, err)
	agent, err := w.svc.CreateTenantMember(w.ctx, w.owner, "m-agent", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindAgent, Name: "Agent",
	})
	mustIdentity(t, err)
	agentSubj, err := authz.NewMemberSubject(tenant, agent.ID)
	mustIdentity(t, err)

	// Issue a no-expiry human token and an agent token before setting tokenMaxDays.
	oldHumanToken, err := w.svc.IssueMemberAccessToken(w.ctx, humanSubj, human.ID, identitybiz.IssueMemberAccessTokenInput{Name: "old-human"})
	mustIdentity(t, err)
	agentToken, err := w.svc.IssueMemberAccessToken(w.ctx, w.owner, agent.ID, identitybiz.IssueMemberAccessTokenInput{Name: "agent-tok"})
	mustIdentity(t, err)
	ownerToken, err := w.svc.IssueMemberAccessToken(w.ctx, w.owner, w.owner.MemberID(), identitybiz.IssueMemberAccessTokenInput{Name: "owner-tok"})
	mustIdentity(t, err)

	// Link and sign in both owner and human with the active OIDC connection.
	for _, item := range []struct {
		subj authz.Subject
		sub  string
	}{
		{w.owner, "owner-sub"},
		{humanSubj, "human-sub"},
	} {
		linkStart, err := w.svc.StartIdentityLink(w.ctx, item.subj, conn.ID, connectionOrigin)
		mustIdentity(t, err)
		_, err = w.finish(tenant, conn.ID, linkStart, item.sub, nil)
		mustIdentity(t, err)
		_, err = w.signIn(tenant, conn.ID, item.sub, nil)
		mustIdentity(t, err)
	}
	ownerOIDC, err := w.signIn(tenant, conn.ID, "owner-sub", nil)
	mustIdentity(t, err)

	// Configure tokenMaxDays = 30 and ssoRequired = true with w.owner as emergency owner.
	maxDays := 30
	_, err = w.svc.UpdateSignInPolicy(w.ctx, w.owner, "p-pat", ownerOIDC.Token, identitybiz.SignInPolicyInput{
		PasswordEnabled: false, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168,
		SSORequired: true, EmergencyMemberIDs: []string{w.owner.MemberID()}, TokenMaxDays: &maxDays,
	})
	mustIdentity(t, err)

	// New tokens require an expiry within tokenMaxDays.
	_, err = w.svc.IssueMemberAccessToken(w.ctx, humanSubj, human.ID, identitybiz.IssueMemberAccessTokenInput{Name: "no-exp"})
	requireIdentityError(t, err, http.StatusBadRequest, "token_expiry_required")
	tooLong := 31
	_, err = w.svc.IssueMemberAccessToken(w.ctx, humanSubj, human.ID, identitybiz.IssueMemberAccessTokenInput{Name: "long-exp", ExpiresInDays: &tooLong})
	requireIdentityError(t, err, http.StatusBadRequest, "token_expiry_too_long")
	validDays := 30
	freshHumanToken, err := w.svc.IssueMemberAccessToken(w.ctx, humanSubj, human.ID, identitybiz.IssueMemberAccessTokenInput{Name: "ok-exp", ExpiresInDays: &validDays})
	mustIdentity(t, err)
	gotSubj, err := w.svc.ResolveMemberAccessToken(w.ctx, tenant, freshHumanToken.Token)
	mustIdentity(t, err)
	if gotSubj != humanSubj {
		t.Fatalf("resolved %+v, want %+v", gotSubj, humanSubj)
	}

	// Existing token stops working once older than tokenMaxDays from creation.
	execIdentity(t, w.ctx, w.db, `UPDATE member_access_tokens SET created_at=clock_timestamp()-interval '31 days' WHERE id=$1`, oldHumanToken.ID)
	_, err = w.svc.ResolveMemberAccessToken(w.ctx, tenant, oldHumanToken.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_access_token")

	// Under ssoRequired, human tokens stop working when SSO last_login_at is older than 30 days.
	execIdentity(t, w.ctx, w.db, `UPDATE external_identities SET last_login_at=clock_timestamp()-interval '31 days' WHERE tenant_id=$1`, tenant)
	_, err = w.svc.ResolveMemberAccessToken(w.ctx, tenant, freshHumanToken.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_access_token")

	// Agent members and emergency owners are exempt from the 30-day SSO check.
	gotAgent, err := w.svc.ResolveMemberAccessToken(w.ctx, tenant, agentToken.Token)
	mustIdentity(t, err)
	if gotAgent != agentSubj {
		t.Fatalf("agent token resolved to %+v, want %+v", gotAgent, agentSubj)
	}
	gotOwner, err := w.svc.ResolveMemberAccessToken(w.ctx, tenant, ownerToken.Token)
	mustIdentity(t, err)
	if gotOwner != w.owner {
		t.Fatalf("emergency owner token resolved to %+v, want %+v", gotOwner, w.owner)
	}

	// After the human signs in with the active connection again, the token works again.
	_, err = w.signIn(tenant, conn.ID, "human-sub", nil)
	mustIdentity(t, err)
	gotSubj, err = w.svc.ResolveMemberAccessToken(w.ctx, tenant, freshHumanToken.Token)
	mustIdentity(t, err)
	if gotSubj != humanSubj {
		t.Fatalf("resolved after SSO sign-in = %+v, want %+v", gotSubj, humanSubj)
	}
}
