package store_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/identityfixture"
)

func TestMemberIdentityOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "identity-admin"}
	otherAdmin := otherTenantAdmin(t, db)
	otherAdmin.RequestID = "identity-other-admin"
	principal := func(member identityfixture.TenantMember) store.Principal {
		return store.Principal{TenantID: member.TenantID, MemberID: member.ID, RequestID: "identity-" + member.ID}
	}
	rejectSession := func(token string) {
		t.Helper()
		_, err := identityServiceForTest(repo).ResolveMemberSession(ctx, token)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
	}
	rejectToken := func(token string) {
		t.Helper()
		_, err := resolveIdentityTokenForTest(ctx, repo, token)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_access_token")
	}

	// An agent is a member without an account.
	_, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindAgent, Name: "分镜智能体", Login: "storyboard"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_tenant_member_sign_in")
	_, err = identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Name: "未声明类型"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_tenant_member_kind")
	_, err = identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "无登录方式"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_tenant_member_sign_in")
	agent, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindAgent, Name: "  分镜智能体  "})
	must(t, err)
	if agent.Kind != identityfixture.MemberKindAgent || agent.Name != "分镜智能体" || !agent.Active || agent.Login != nil || agent.LoginActivated {
		t.Fatalf("invalid agent member: %+v", agent)
	}
	var hasAccount bool
	must(t, db.QueryRowContext(ctx, `SELECT user_id IS NOT NULL FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`,
		agent.TenantID, agent.ID).Scan(&hasAccount))
	if hasAccount {
		t.Fatal("an agent member received a sign-in account")
	}
	directory, err := identityServiceForTest(repo).TenantMembers(ctx, identitySubjectForTest(admin))
	must(t, err)
	if !slices.ContainsFunc(directory, func(member identityfixture.TenantMember) bool {
		return member.ID == agent.ID && member.Kind == identityfixture.MemberKindAgent && member.Name == agent.Name
	}) {
		t.Fatalf("the tenant directory omits the agent: %+v", directory)
	}
	if active, err := repo.ActiveTenantMember(ctx, principal(agent)); err != nil || !active {
		t.Fatalf("the agent is not an active member: %v %v", active, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), store.DemoProjectID, agent.ID, "editor")
	must(t, err)
	projectMembers, err := definitionServiceForTest(repo).ProjectMembers(ctx, definitionActorForTest(admin), store.DemoProjectID)
	must(t, err)
	if !slices.Contains(projectMembers, definitionfixture.ProjectMember{ID: agent.ID, Name: agent.Name, Role: "editor"}) {
		t.Fatalf("the agent did not join the project like any other member: %+v", projectMembers)
	}
	if visible, err := definitionServiceForTest(repo).ProjectMembers(ctx, definitionActorForTest(principal(agent)), store.DemoProjectID); err != nil || len(visible) != len(projectMembers) {
		t.Fatalf("the agent cannot read its own project: %v %v", visible, err)
	}
	_, err = identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), agent.ID)
	requireDomainError(t, err, http.StatusConflict, "member_has_no_account")
	_, err = identityServiceForTest(repo).SetTenantMemberLogin(ctx, identitySubjectForTest(admin), agent.ID, "storyboard")
	requireDomainError(t, err, http.StatusConflict, "member_has_no_account")
	err = identityServiceForTest(repo).BindMemberOIDC(ctx, agent.TenantID, agent.ID, "https://identity.example.test/ones", "agent-subject")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")

	// A person signs in with a local login once they have chosen a password through a setup link.
	_, err = identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "林晨", Login: "ab"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_login")
	person, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "林晨", Login: " Lin.Chen@Studio.Example "})
	must(t, err)
	if person.Kind != identityfixture.MemberKindHuman || person.Login == nil || *person.Login != "lin.chen@studio.example" || person.LoginActivated {
		t.Fatalf("invalid local-login member: %+v", person)
	}
	_, err = identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "冒名者", Login: "LIN.CHEN@studio.example"})
	requireDomainError(t, err, http.StatusConflict, "login_taken")
	const password, replacement = "correct horse battery", "another staple entirely"
	login := func(login, password, tenantID string) (identityfixture.MemberSessionCredential, error) {
		return identityServiceForTest(repo).PasswordLogin(ctx, identityfixture.PasswordLoginInput{Login: login, Password: password, TenantID: tenantID})
	}
	_, err = login(*person.Login, password, "")
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = login("nobody@studio.example", password, "")
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")

	_, err = identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(principal(person)), person.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(otherAdmin), person.ID)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	superseded, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	must(t, err)
	setup, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	must(t, err)
	if !strings.HasPrefix(setup.Token, identityfixture.PasswordSetupTokenPrefix) || setup.Token == superseded.Token ||
		setup.MemberID != person.ID || setup.Login != *person.Login || !setup.ExpiresAt.After(time.Now().Add(71*time.Hour)) {
		t.Fatalf("invalid password setup link: %+v", setup)
	}
	_, err = identityServiceForTest(repo).PasswordSetupInvitation(ctx, superseded.Token)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = identityServiceForTest(repo).CompletePasswordSetup(ctx, superseded.Token, password)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	invitation, err := identityServiceForTest(repo).PasswordSetupInvitation(ctx, setup.Token)
	must(t, err)
	if invitation.Login != *person.Login || invitation.MemberName != "林晨" || invitation.TenantName == "" || !invitation.ExpiresAt.Equal(setup.ExpiresAt) {
		t.Fatalf("invalid password setup invitation: %+v", invitation)
	}
	_, err = identityServiceForTest(repo).CompletePasswordSetup(ctx, setup.Token, "too short")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_password")
	first, err := identityServiceForTest(repo).CompletePasswordSetup(ctx, setup.Token, password)
	must(t, err)
	session, err := identityServiceForTest(repo).ResolveMemberSession(ctx, first.Token)
	must(t, err)
	if session.TenantID != person.TenantID || session.MemberID != person.ID || session.Name != "林晨" {
		t.Fatalf("the setup link signed in the wrong member: %+v", session)
	}
	_, err = identityServiceForTest(repo).CompletePasswordSetup(ctx, setup.Token, replacement)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	var storedSecrets int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM user_password_logins WHERE password_hash LIKE '%' || $1 || '%'`, password).Scan(&storedSecrets))
	if storedSecrets != 0 {
		t.Fatal("the password was stored in clear text")
	}
	if detail, err := identityServiceForTest(repo).TenantMember(ctx, identitySubjectForTest(admin), person.ID); err != nil || !detail.LoginActivated || detail.LastLoginAt == nil {
		t.Fatalf("the directory does not show the activated login: %+v %v", detail, err)
	}

	// Five consecutive failures lock the login, even against the right password.
	for range 5 {
		_, err = login(*person.Login, "not the password", "")
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	}
	_, err = login(*person.Login, password, "")
	requireDomainError(t, err, http.StatusTooManyRequests, "login_temporarily_locked")
	_, err = db.ExecContext(ctx, `UPDATE user_password_logins SET locked_until = clock_timestamp() - interval '1 second' WHERE login = $1`, *person.Login)
	must(t, err)
	second, err := login(" LIN.CHEN@studio.example ", password, "")
	must(t, err)
	var failures int
	must(t, db.QueryRowContext(ctx, `SELECT failed_attempts FROM user_password_logins WHERE login = $1`, *person.Login).Scan(&failures))
	if failures != 0 || second.MemberID != person.ID {
		t.Fatalf("a successful login did not clear the failure count: %d %+v", failures, second)
	}
	_, err = login(*person.Login, password, otherAdmin.TenantID)
	requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")

	// Changing the password keeps the session that asked for it and ends the others.
	err = identityServiceForTest(repo).ChangePassword(ctx, identitySubjectForTest(principal(person)), second.Token, "not the password", replacement)
	requireDomainError(t, err, http.StatusForbidden, "invalid_current_password")
	err = identityServiceForTest(repo).ChangePassword(ctx, identitySubjectForTest(principal(agent)), "", password, replacement)
	requireDomainError(t, err, http.StatusConflict, "password_login_not_configured")
	must(t, identityServiceForTest(repo).ChangePassword(ctx, identitySubjectForTest(principal(person)), second.Token, password, replacement))
	rejectSession(first.Token)
	if _, err := identityServiceForTest(repo).ResolveMemberSession(ctx, second.Token); err != nil {
		t.Fatalf("changing the password ended the session that changed it: %v", err)
	}
	_, err = login(*person.Login, password, "")
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	third, err := login(*person.Login, replacement, "")
	must(t, err)

	// A reset link is the administrator's recovery path and signs every device out.
	reset, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	must(t, err)
	recovered, err := identityServiceForTest(repo).CompletePasswordSetup(ctx, reset.Token, password)
	must(t, err)
	rejectSession(second.Token)
	rejectSession(third.Token)
	renamed, err := identityServiceForTest(repo).SetTenantMemberLogin(ctx, identitySubjectForTest(admin), person.ID, "lin.chen")
	must(t, err)
	if renamed.Login == nil || *renamed.Login != "lin.chen" || !renamed.LoginActivated {
		t.Fatalf("renaming the login lost the password: %+v", renamed)
	}
	_, err = login("lin.chen@studio.example", password, "")
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	if _, err := login("lin.chen", password, ""); err != nil {
		t.Fatalf("the renamed login cannot sign in: %v", err)
	}

	// Access tokens: an administrator issues an agent's, a person issues their own.
	_, err = identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(principal(agent)), agent.ID, identityfixture.IssueMemberAccessTokenInput{Name: "自签"})
	requireDomainError(t, err, http.StatusForbidden, "agent_token_admin_only")
	_, err = identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(principal(person)), agent.ID, identityfixture.IssueMemberAccessTokenInput{Name: "越权"})
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(admin), person.ID, identityfixture.IssueMemberAccessTokenInput{Name: "代签"})
	requireDomainError(t, err, http.StatusForbidden, "member_token_self_service_only")
	_, err = identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identityfixture.IssueMemberAccessTokenInput{Name: " "})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_access_token_name")
	days := 0
	_, err = identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identityfixture.IssueMemberAccessTokenInput{Name: "渲染节点", ExpiresInDays: &days})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_access_token_expiry")
	days = 30
	agentToken, err := identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identityfixture.IssueMemberAccessTokenInput{Name: "  渲染节点  ", ExpiresInDays: &days})
	must(t, err)
	if !strings.HasPrefix(agentToken.Token, identityfixture.MemberAccessTokenPrefix) || agentToken.Name != "渲染节点" || agentToken.MemberID != agent.ID ||
		agentToken.IssuedBy != admin.MemberID || agentToken.ExpiresAt == nil || !agentToken.ExpiresAt.After(time.Now().Add(29*24*time.Hour)) ||
		agentToken.LastUsedAt != nil || agentToken.RevokedAt != nil {
		t.Fatalf("invalid agent access token: %+v", agentToken.MemberAccessToken)
	}
	resolved, err := resolveIdentityTokenForTest(ctx, repo, agentToken.Token)
	must(t, err)
	if resolved.TenantID != agent.TenantID || resolved.MemberID != agent.ID || resolved.IsApplication() {
		t.Fatalf("the access token resolved to the wrong member: %+v", resolved)
	}
	listed, err := identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(principal(agent)), agent.ID)
	must(t, err)
	if len(listed) != 1 || listed[0].ID != agentToken.ID || listed[0].LastUsedAt == nil {
		t.Fatalf("the token list does not show the token in use: %+v", listed)
	}
	_, err = identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(principal(person)), agent.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(otherAdmin), agent.ID)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	personToken, err := identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(principal(person)), person.ID, identityfixture.IssueMemberAccessTokenInput{Name: "命令行"})
	must(t, err)
	if personToken.ExpiresAt != nil {
		t.Fatalf("a token issued without an expiry expires: %+v", personToken.MemberAccessToken)
	}
	if resolved, err := resolveIdentityTokenForTest(ctx, repo, personToken.Token); err != nil || resolved.MemberID != person.ID {
		t.Fatalf("a personal access token did not resolve: %+v %v", resolved, err)
	}
	rejectToken(strings.Replace(personToken.Token, identityfixture.MemberAccessTokenPrefix, identityfixture.MemberSessionTokenPrefix, 1))
	rejectToken(personToken.Token[:len(personToken.Token)-1] + "!")

	// Pausing a tenant agent temporarily disables its tokens. Suspending a global account revokes its credentials.
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, agent.ID, false)
	must(t, err)
	rejectToken(agentToken.Token)
	_, err = identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(principal(agent)), agent.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	err = identityServiceForTest(repo).RevokeMemberAccessToken(ctx, identitySubjectForTest(principal(agent)), agent.ID, agentToken.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	pausedTokens, err := identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(admin), agent.ID)
	must(t, err)
	if len(pausedTokens) != 1 || pausedTokens[0].ID != agentToken.ID || pausedTokens[0].RevokedAt != nil {
		t.Fatalf("the administrator cannot inspect the paused agent's unchanged token: %+v", pausedTokens)
	}
	_, err = identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identityfixture.IssueMemberAccessTokenInput{Name: "停用后"})
	requireDomainError(t, err, http.StatusConflict, "tenant_member_inactive")
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, agent.ID, true)
	must(t, err)
	if _, err := resolveIdentityTokenForTest(ctx, repo, agentToken.Token); err != nil {
		t.Fatalf("resuming the agent did not restore its token: %v", err)
	}
	pending, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE users SET status = 'suspended', suspended_at = clock_timestamp()
		WHERE id = (SELECT user_id FROM user_password_logins WHERE login = 'lin.chen')`)
	must(t, err)
	rejectSession(recovered.Token)
	rejectToken(personToken.Token)
	_, err = identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(principal(person)), person.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	err = identityServiceForTest(repo).RevokeMemberAccessToken(ctx, identitySubjectForTest(principal(person)), person.ID, personToken.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(principal(person)), person.ID, identityfixture.IssueMemberAccessTokenInput{Name: "停用账号"})
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = login("lin.chen", password, "")
	requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")
	_, err = db.ExecContext(ctx, `UPDATE users SET status = 'active', suspended_at = NULL
		WHERE id = (SELECT user_id FROM user_password_logins WHERE login = 'lin.chen')`)
	must(t, err)
	rejectSession(recovered.Token)
	rejectToken(personToken.Token)
	_, err = identityServiceForTest(repo).PasswordSetupInvitation(ctx, pending.Token)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = identityServiceForTest(repo).CompletePasswordSetup(ctx, pending.Token, replacement)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	newPersonToken, err := identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(principal(person)), person.ID, identityfixture.IssueMemberAccessTokenInput{Name: "新令牌"})
	must(t, err)
	_, err = resolveIdentityTokenForTest(ctx, repo, newPersonToken.Token)
	must(t, err)
	humanPendingSetup, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	must(t, err)
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, person.ID, false)
	must(t, err)
	_, err = login("lin.chen", password, "")
	requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")
	_, err = identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), person.ID)
	requireDomainError(t, err, http.StatusConflict, "tenant_member_inactive")
	rejectToken(newPersonToken.Token)
	// Reactivating a human member must NOT revive previously revoked tokens or unused password setup links.
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, person.ID, true)
	must(t, err)
	rejectToken(newPersonToken.Token)
	_, err = identityServiceForTest(repo).PasswordSetupInvitation(ctx, humanPendingSetup.Token)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, person.ID, false)
	must(t, err)

	// Revocation is final and idempotent; expiry needs no action.
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, agent.ID, false)
	must(t, err)
	must(t, identityServiceForTest(repo).RevokeMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, agentToken.ID))
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, agent.ID, true)
	must(t, err)
	must(t, identityServiceForTest(repo).RevokeMemberAccessToken(ctx, identitySubjectForTest(principal(agent)), agent.ID, agentToken.ID))
	rejectToken(agentToken.Token)
	err = identityServiceForTest(repo).RevokeMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, personToken.ID)
	requireDomainError(t, err, http.StatusNotFound, "member_access_token_not_found")
	err = identityServiceForTest(repo).RevokeMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, "not-a-token-id")
	requireDomainError(t, err, http.StatusNotFound, "member_access_token_not_found")
	expiring, err := identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(admin), agent.ID, identityfixture.IssueMemberAccessTokenInput{Name: "短期", ExpiresInDays: &days})
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE member_access_tokens SET created_at = created_at - interval '2 days',
		expires_at = clock_timestamp() - interval '1 second' WHERE id = $1`, expiring.ID)
	must(t, err)
	rejectToken(expiring.Token)
	listed, err = identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(admin), agent.ID)
	must(t, err)
	if len(listed) != 2 || listed[0].ID != expiring.ID && listed[1].ID != expiring.ID ||
		!slices.ContainsFunc(listed, func(token identityfixture.MemberAccessToken) bool {
			return token.ID == agentToken.ID && token.RevokedAt != nil
		}) {
		t.Fatalf("revoked and expired tokens left the record: %+v", listed)
	}

	// An account shared with another organization is out of a tenant administrator's reach.
	shared := identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "周远", Login: "zhou.yuan",
		Issuer: "https://identity.example.test/ones", Subject: "identity-shared"}
	local, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, shared)
	must(t, err)
	firstSharedSetup, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), local.ID)
	must(t, err)
	localSession, err := identityServiceForTest(repo).CompletePasswordSetup(ctx, firstSharedSetup.Token, password)
	must(t, err)
	sharedSetup, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(admin), local.ID)
	must(t, err)
	_, err = identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, shared)
	requireDomainError(t, err, http.StatusConflict, "member_account_exists")
	shared.Login = ""
	foreign, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, shared)
	must(t, err)
	if foreign.Login == nil || *foreign.Login != "zhou.yuan" {
		t.Fatalf("the second membership does not show the account's login: %+v", foreign)
	}
	for _, actor := range []store.Principal{admin, otherAdmin} {
		memberID := local.ID
		if actor.TenantID == foreign.TenantID {
			memberID = foreign.ID
		}
		_, err = identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(actor), memberID)
		requireDomainError(t, err, http.StatusConflict, "account_spans_tenants")
		_, err = identityServiceForTest(repo).SetTenantMemberLogin(ctx, identitySubjectForTest(actor), memberID, "taken.over")
		requireDomainError(t, err, http.StatusConflict, "account_spans_tenants")
	}
	_, err = identityServiceForTest(repo).PasswordSetupInvitation(ctx, sharedSetup.Token)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = identityServiceForTest(repo).CompletePasswordSetup(ctx, sharedSetup.Token, replacement)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, localSession.Token)
	must(t, err)
	_, err = login("zhou.yuan", password, "")
	requireDomainError(t, err, http.StatusConflict, "tenant_selection_required")
	chosen, err := login("zhou.yuan", password, foreign.TenantID)
	must(t, err)
	if chosen.TenantID != foreign.TenantID || chosen.MemberID != foreign.ID {
		t.Fatalf("the login entered the wrong organization: %+v", chosen)
	}
	operatorRecovery, err := identityServiceForTest(repo).OperatorPasswordSetup(ctx, local.TenantID, local.ID)
	must(t, err)
	_, err = identityServiceForTest(repo).CompletePasswordSetup(ctx, operatorRecovery.Token, replacement)
	must(t, err)
	rejectSession(chosen.Token)

	issuer, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "另一位管理员", Login: "another-admin"})
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, issuer.ID))
	target, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "新成员", Login: "another-member"})
	must(t, err)
	issuerSetup, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(principal(issuer)), target.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM tenant_admins WHERE (tenant_id, member_id) = ($1, $2)`, issuer.TenantID, issuer.ID)
	must(t, err)
	_, err = identityServiceForTest(repo).PasswordSetupInvitation(ctx, issuerSetup.Token)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = identityServiceForTest(repo).CompletePasswordSetup(ctx, issuerSetup.Token, password)
	requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = login(*target.Login, password, "")
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")

	var passwordSessions int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_sessions WHERE issuer IS NULL AND subject IS NULL`).Scan(&passwordSessions))
	if passwordSessions < 6 {
		t.Fatalf("password sessions carry an OIDC binding: %d", passwordSessions)
	}
}
