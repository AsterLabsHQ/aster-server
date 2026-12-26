package identity_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMemberIdentityOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "identity-admin"}
	otherAdmin := otherTenantAdmin(t, db)
	otherAdmin.RequestID = "identity-other-admin"
	principal := func(member identitybiz.TenantMember) testworld.Actor {
		return testworld.Actor{TenantID: member.TenantID, MemberID: member.ID, RequestID: "identity-" + member.ID}
	}
	rejectSession := func(token string) {
		t.Helper()
		_, err := repo.Identity.ResolveMemberSession(ctx, admin.TenantID, token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	}
	rejectToken := func(token string) {
		t.Helper()
		_, err := repo.Identity.ResolveMemberAccessToken(ctx, admin.TenantID, token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_access_token")
	}

	// An agent is a member without an account.
	_, err := repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindAgent, Name: "分镜智能体", Login: "storyboard"})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_tenant_member_sign_in")
	_, err = repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Name: "未声明类型"})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_tenant_member_kind")
	_, err = repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindHuman, Name: "无登录方式"})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_tenant_member_sign_in")
	agent, err := repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindAgent, Name: "  分镜智能体  "})
	mustIdentity(t, err)
	if agent.Kind != identity.MemberKindAgent || agent.Name != "分镜智能体" || !agent.Active || agent.Login != nil || agent.LoginActivated {
		t.Fatalf("invalid agent member: %+v", agent)
	}
	var hasAccount bool
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT user_id IS NOT NULL FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`,
		agent.TenantID, agent.ID).Scan(&hasAccount))
	if hasAccount {
		t.Fatal("an agent member received a sign-in account")
	}
	directory, err := repo.Identity.TenantMembers(ctx, identitySubjectForTest(admin))
	mustIdentity(t, err)
	if !slices.ContainsFunc(directory, func(member identitybiz.TenantMember) bool {
		return member.ID == agent.ID && member.Kind == identity.MemberKindAgent && member.Name == agent.Name
	}) {
		t.Fatalf("the tenant directory omits the agent: %+v", directory)
	}
	if active, err := repo.Identity.Me(ctx, identitySubjectForTest(principal(agent))); err != nil || active.ID != agent.ID {
		t.Fatalf("the agent is not an active member: %v %v", active, err)
	}
	_, err = repo.Definition.SetProjectMember(ctx, memberIdentityDefinitionActor(admin), schema.DemoProjectID, agent.ID, "editor")
	mustIdentity(t, err)
	projectMembers, err := repo.Definition.ProjectMembers(ctx, memberIdentityDefinitionActor(admin), schema.DemoProjectID)
	mustIdentity(t, err)
	if !slices.Contains(projectMembers, definitionfixture.ProjectMember{ID: agent.ID, Name: agent.Name, Role: "editor", Kind: identity.MemberKindAgent}) {
		t.Fatalf("the agent did not join the project like any other member: %+v", projectMembers)
	}
	if visible, err := repo.Definition.ProjectMembers(ctx, memberIdentityDefinitionActor(principal(agent)), schema.DemoProjectID); err != nil || len(visible) != len(projectMembers) {
		t.Fatalf("the agent cannot read its own project: %v %v", visible, err)
	}
	_, err = repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(admin), agent.ID)
	requireIdentityError(t, err, http.StatusConflict, "member_has_no_account")
	_, err = repo.Identity.SetTenantMemberLogin(ctx, identitySubjectForTest(admin), agent.ID, "storyboard")
	requireIdentityError(t, err, http.StatusConflict, "member_has_no_account")

	// A person signs in with a local login once they have chosen a password through a setup link.
	_, err = repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindHuman, Name: "林晨", Login: "ab"})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_login")
	person, err := repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindHuman, Name: "林晨", Login: " Lin.Chen-Old "})
	mustIdentity(t, err)
	if person.Kind != identity.MemberKindHuman || person.Login == nil || *person.Login != "lin.chen-old" || person.LoginActivated {
		t.Fatalf("invalid local-login member: %+v", person)
	}
	_, err = repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindHuman, Name: "同名成员", Login: "LIN.CHEN-OLD"})
	mustIdentity(t, err)
	const password, replacement = "correct horse battery", "another staple entirely"
	login := func(login, password, tenantID string) (identitybiz.MemberSessionCredential, error) {
		if tenantID == "" {
			tenantID = admin.TenantID
		}
		return repo.Identity.PasswordLogin(ctx, tenantID, identitybiz.PasswordLoginInput{Login: login, Password: password})
	}
	_, err = login(*person.Login, password, "")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = login("nobody@studio.example", password, "")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")

	_, err = repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(principal(person)), person.ID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(otherAdmin), person.ID)
	requireIdentityError(t, err, http.StatusNotFound, "tenant_member_not_found")
	superseded, err := repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	mustIdentity(t, err)
	setup, err := repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	mustIdentity(t, err)
	if !strings.HasPrefix(setup.Token, identity.PasswordSetupTokenPrefix) || setup.Token == superseded.Token ||
		setup.MemberID != person.ID || setup.Login != *person.Login || !setup.ExpiresAt.After(time.Now().Add(71*time.Hour)) {
		t.Fatalf("invalid password setup link: %+v", setup)
	}
	_, err = repo.Identity.MemberPasswordSetup(ctx, admin.TenantID, superseded.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, superseded.Token, password)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	invitation, err := repo.Identity.MemberPasswordSetup(ctx, admin.TenantID, setup.Token)
	mustIdentity(t, err)
	if invitation.Login != *person.Login || invitation.MemberName != "林晨" || invitation.TenantName == "" || !invitation.ExpiresAt.Equal(setup.ExpiresAt) {
		t.Fatalf("invalid password setup invitation: %+v", invitation)
	}
	_, err = repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, setup.Token, "too short")
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_password")
	first, err := repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, setup.Token, password)
	mustIdentity(t, err)
	session, err := repo.Identity.ResolveMemberSession(ctx, admin.TenantID, first.Token)
	mustIdentity(t, err)
	if session.TenantID != person.TenantID || session.MemberID != person.ID || session.Name != "林晨" {
		t.Fatalf("the setup link signed in the wrong member: %+v", session)
	}
	_, err = repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, setup.Token, replacement)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	var storedSecrets int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_passwords WHERE password_hash LIKE '%' || $1 || '%'`, password).Scan(&storedSecrets))
	if storedSecrets != 0 {
		t.Fatal("the password was stored in clear text")
	}
	if detail, err := repo.Identity.TenantMember(ctx, identitySubjectForTest(admin), person.ID); err != nil || !detail.LoginActivated || detail.LastLoginAt == nil {
		t.Fatalf("the directory does not show the activated login: %+v %v", detail, err)
	}

	// Five consecutive failures lock the login, even against the right password.
	for range 5 {
		_, err = login(*person.Login, "not the password", "")
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	}
	_, err = login(*person.Login, password, "")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = db.ExecContext(ctx, `UPDATE account_passwords SET locked_until = clock_timestamp() - interval '1 second' WHERE user_id=(SELECT user_id FROM managed_logins WHERE login=$1 AND tenant_id=$2)`, *person.Login, admin.TenantID)
	mustIdentity(t, err)
	second, err := login(" LIN.CHEN-OLD ", password, "")
	mustIdentity(t, err)
	var failures int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT failed_attempts FROM account_passwords WHERE user_id=(SELECT user_id FROM managed_logins WHERE login=$1 AND tenant_id=$2)`, *person.Login, admin.TenantID).Scan(&failures))
	if failures != 0 || second.MemberID != person.ID {
		t.Fatalf("a successful login did not clear the failure count: %d %+v", failures, second)
	}
	_, err = login(*person.Login, password, otherAdmin.TenantID)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")

	// Changing the password rotates the current session and ends the others.
	_, err = repo.Identity.ChangePassword(ctx, identitySubjectForTest(principal(person)), second.Token, "not the password", replacement)
	requireIdentityError(t, err, http.StatusForbidden, "invalid_current_password")
	_, err = repo.Identity.ChangePassword(ctx, identitySubjectForTest(principal(agent)), "", password, replacement)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	rotated, err := repo.Identity.ChangePassword(ctx, identitySubjectForTest(principal(person)), second.Token, password, replacement)
	mustIdentity(t, err)
	rejectSession(first.Token)
	rejectSession(second.Token)
	if _, err := repo.Identity.ResolveMemberSession(ctx, admin.TenantID, rotated.Token); err != nil {
		t.Fatalf("changing the password ended the session that changed it: %v", err)
	}
	_, err = login(*person.Login, password, "")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	third, err := login(*person.Login, replacement, "")
	mustIdentity(t, err)

	// A reset link is the administrator's recovery path and signs every device out.
	reset, err := repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	mustIdentity(t, err)
	recovered, err := repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, reset.Token, password)
	mustIdentity(t, err)
	rejectSession(rotated.Token)
	rejectSession(third.Token)
	renamed, err := repo.Identity.SetTenantMemberLogin(ctx, identitySubjectForTest(admin), person.ID, "lin.chen")
	mustIdentity(t, err)
	if renamed.Login == nil || *renamed.Login != "lin.chen" || !renamed.LoginActivated {
		t.Fatalf("renaming the login lost the password: %+v", renamed)
	}
	_, err = login("lin.chen-old", password, "")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	if _, err := login("lin.chen", password, ""); err != nil {
		t.Fatalf("the renamed login cannot sign in: %v", err)
	}

	// Access tokens: an administrator issues an agent's, a person issues their own.
	_, err = repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(principal(agent)), agent.ID, identitybiz.IssueMemberAccessTokenInput{Name: "自签"})
	requireIdentityError(t, err, http.StatusForbidden, "agent_token_admin_only")
	_, err = repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(principal(person)), agent.ID, identitybiz.IssueMemberAccessTokenInput{Name: "越权"})
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(admin), person.ID, identitybiz.IssueMemberAccessTokenInput{Name: "代签"})
	requireIdentityError(t, err, http.StatusForbidden, "member_token_self_service_only")
	_, err = repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identitybiz.IssueMemberAccessTokenInput{Name: " "})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_member_access_token_name")
	days := 0
	_, err = repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identitybiz.IssueMemberAccessTokenInput{Name: "渲染节点", ExpiresInDays: &days})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_member_access_token_expiry")
	days = 30
	agentToken, err := repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identitybiz.IssueMemberAccessTokenInput{Name: "  渲染节点  ", ExpiresInDays: &days})
	mustIdentity(t, err)
	if !strings.HasPrefix(agentToken.Token, identitybiz.MemberAccessTokenPrefix) || agentToken.Name != "渲染节点" || agentToken.MemberID != agent.ID ||
		agentToken.IssuedBy != admin.MemberID || agentToken.ExpiresAt == nil || !agentToken.ExpiresAt.After(time.Now().Add(29*24*time.Hour)) ||
		agentToken.LastUsedAt != nil || agentToken.RevokedAt != nil {
		t.Fatalf("invalid agent access token: %+v", agentToken.MemberAccessToken)
	}
	resolved, err := repo.Identity.ResolveMemberAccessToken(ctx, admin.TenantID, agentToken.Token)
	mustIdentity(t, err)
	if resolved.TenantID() != agent.TenantID || resolved.MemberID() != agent.ID || resolved.Kind() != authz.Member {
		t.Fatalf("the access token resolved to the wrong member: %+v", resolved)
	}
	listed, err := repo.Identity.MemberAccessTokens(ctx, identitySubjectForTest(principal(agent)), agent.ID)
	mustIdentity(t, err)
	if len(listed) != 1 || listed[0].ID != agentToken.ID || listed[0].LastUsedAt == nil {
		t.Fatalf("the token list does not show the token in use: %+v", listed)
	}
	_, err = repo.Identity.MemberAccessTokens(ctx, identitySubjectForTest(principal(person)), agent.ID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Identity.MemberAccessTokens(ctx, identitySubjectForTest(otherAdmin), agent.ID)
	requireIdentityError(t, err, http.StatusNotFound, "tenant_member_not_found")
	personToken, err := repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(principal(person)), person.ID, identitybiz.IssueMemberAccessTokenInput{Name: "命令行"})
	mustIdentity(t, err)
	if personToken.ExpiresAt != nil {
		t.Fatalf("a token issued without an expiry expires: %+v", personToken.MemberAccessToken)
	}
	if resolved, err := repo.Identity.ResolveMemberAccessToken(ctx, admin.TenantID, personToken.Token); err != nil || resolved.MemberID() != person.ID {
		t.Fatalf("a personal access token did not resolve: %+v %v", resolved, err)
	}
	rejectToken(strings.Replace(personToken.Token, identitybiz.MemberAccessTokenPrefix, identitybiz.MemberSessionTokenPrefix, 1))
	rejectToken(personToken.Token[:len(personToken.Token)-1] + "!")

	// Pausing a tenant agent temporarily disables its tokens. Suspending a global account revokes its credentials.
	_, err = repo.Identity.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, agent.ID, false)
	mustIdentity(t, err)
	rejectToken(agentToken.Token)
	_, err = repo.Identity.MemberAccessTokens(ctx, identitySubjectForTest(principal(agent)), agent.ID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
	err = repo.Identity.RevokeMemberAccessToken(ctx, identitySubjectForTest(principal(agent)), agent.ID, agentToken.ID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
	pausedTokens, err := repo.Identity.MemberAccessTokens(ctx, identitySubjectForTest(admin), agent.ID)
	mustIdentity(t, err)
	if len(pausedTokens) != 1 || pausedTokens[0].ID != agentToken.ID || pausedTokens[0].RevokedAt != nil {
		t.Fatalf("the administrator cannot inspect the paused agent's unchanged token: %+v", pausedTokens)
	}
	_, err = repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identitybiz.IssueMemberAccessTokenInput{Name: "停用后"})
	requireIdentityError(t, err, http.StatusConflict, "tenant_member_inactive")
	_, err = repo.Identity.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, agent.ID, true)
	mustIdentity(t, err)
	if _, err := repo.Identity.ResolveMemberAccessToken(ctx, admin.TenantID, agentToken.Token); err != nil {
		t.Fatalf("resuming the agent did not restore its token: %v", err)
	}
	pending, err := repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	mustIdentity(t, err)
	_, err = db.ExecContext(ctx, `UPDATE users SET status = 'suspended', suspended_at = clock_timestamp()
		WHERE id = (SELECT user_id FROM managed_logins WHERE tenant_id=$1 AND login='lin.chen')`, admin.TenantID)
	mustIdentity(t, err)
	rejectSession(recovered.Token)
	rejectToken(personToken.Token)
	_, err = repo.Identity.MemberAccessTokens(ctx, identitySubjectForTest(principal(person)), person.ID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
	err = repo.Identity.RevokeMemberAccessToken(ctx, identitySubjectForTest(principal(person)), person.ID, personToken.ID)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(principal(person)), person.ID, identitybiz.IssueMemberAccessTokenInput{Name: "停用账号"})
	requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = login("lin.chen", password, "")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = db.ExecContext(ctx, `UPDATE users SET status = 'active', suspended_at = NULL
		WHERE id = (SELECT user_id FROM managed_logins WHERE tenant_id=$1 AND login='lin.chen')`, admin.TenantID)
	mustIdentity(t, err)
	rejectSession(recovered.Token)
	rejectToken(personToken.Token)
	_, err = repo.Identity.MemberPasswordSetup(ctx, admin.TenantID, pending.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, pending.Token, replacement)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	newPersonToken, err := repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(principal(person)), person.ID, identitybiz.IssueMemberAccessTokenInput{Name: "新令牌"})
	mustIdentity(t, err)
	_, err = repo.Identity.ResolveMemberAccessToken(ctx, admin.TenantID, newPersonToken.Token)
	mustIdentity(t, err)
	humanPendingSetup, err := repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	mustIdentity(t, err)
	_, err = repo.Identity.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, person.ID, false)
	mustIdentity(t, err)
	_, err = login("lin.chen", password, "")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	requireIdentityError(t, err, http.StatusConflict, "tenant_member_inactive")
	rejectToken(newPersonToken.Token)
	// Reactivating a human member must NOT revive previously revoked tokens or unused password setup links.
	_, err = repo.Identity.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, person.ID, true)
	mustIdentity(t, err)
	rejectToken(newPersonToken.Token)
	_, err = repo.Identity.MemberPasswordSetup(ctx, admin.TenantID, humanPendingSetup.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = repo.Identity.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, person.ID, false)
	mustIdentity(t, err)

	// Revocation is final and idempotent; expiry needs no action.
	_, err = repo.Identity.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, agent.ID, false)
	mustIdentity(t, err)
	mustIdentity(t, repo.Identity.RevokeMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, agentToken.ID))
	_, err = repo.Identity.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, agent.ID, true)
	mustIdentity(t, err)
	mustIdentity(t, repo.Identity.RevokeMemberAccessToken(ctx, identitySubjectForTest(principal(agent)), agent.ID, agentToken.ID))
	rejectToken(agentToken.Token)
	err = repo.Identity.RevokeMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, personToken.ID)
	requireIdentityError(t, err, http.StatusNotFound, "member_access_token_not_found")
	err = repo.Identity.RevokeMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, "not-a-token-id")
	requireIdentityError(t, err, http.StatusNotFound, "member_access_token_not_found")
	expiring, err := repo.Identity.IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identitybiz.IssueMemberAccessTokenInput{Name: "短期", ExpiresInDays: &days})
	mustIdentity(t, err)
	_, err = db.ExecContext(ctx, `UPDATE member_access_tokens SET created_at = created_at - interval '2 days',
		expires_at = clock_timestamp() - interval '1 second' WHERE id = $1`, expiring.ID)
	mustIdentity(t, err)
	rejectToken(expiring.Token)
	listed, err = repo.Identity.MemberAccessTokens(ctx, identitySubjectForTest(admin), agent.ID)
	mustIdentity(t, err)
	if len(listed) != 2 || listed[0].ID != expiring.ID && listed[1].ID != expiring.ID ||
		!slices.ContainsFunc(listed, func(token identitybiz.MemberAccessToken) bool {
			return token.ID == agentToken.ID && token.RevokedAt != nil
		}) {
		t.Fatalf("revoked and expired tokens left the record: %+v", listed)
	}

	issuer, err := repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindHuman, Name: "另一位管理员", Login: "another-admin"})
	mustIdentity(t, err)
	execIdentity(t, ctx, db, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,$2,'admin')`, admin.TenantID, issuer.ID)
	target, err := repo.Identity.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindHuman, Name: "新成员", Login: "another-member"})
	mustIdentity(t, err)
	issuerSetup, err := repo.Identity.IssuePasswordSetup(ctx, identitySubjectForTest(principal(issuer)), target.ID)
	mustIdentity(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM tenant_admins WHERE (tenant_id, member_id) = ($1, $2)`, issuer.TenantID, issuer.ID)
	mustIdentity(t, err)
	_, err = repo.Identity.MemberPasswordSetup(ctx, admin.TenantID, issuerSetup.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, issuerSetup.Token, password)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = login(*target.Login, password, "")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")

	var passwordSessions int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_sessions WHERE method IN ('password','password_setup')`).Scan(&passwordSessions))
	if passwordSessions < 6 {
		t.Fatalf("expected password sessions, got %d", passwordSessions)
	}
}

func memberIdentityDefinitionActor(actor testworld.Actor) configmodel.Actor {
	return configmodel.Actor{Subject: identitySubjectForTest(actor), RequestID: actor.RequestID}
}
