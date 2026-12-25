package identity_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

const connectionOrigin = "https://acme.example"

type connectionWorld struct {
	*testing.T
	ctx      context.Context
	db       *sql.DB
	svc      *identity.Service
	provider *identity.ProviderFixture
	owner    authz.Subject
	token    string
}

func newConnectionWorld(t *testing.T) *connectionWorld {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	w := &connectionWorld{T: t, ctx: ctx, db: openIdentityTestDB(t, ctx), provider: identity.NewProviderFixture(t)}
	secrets, err := identity.NewSecrets(make([]byte, 32))
	mustIdentity(t, err)
	w.svc = identity.NewService(platformdb.NewTxManager(w.db), identity.WithSecrets(secrets), identity.WithOIDCClient(w.provider.Client()))
	w.owner, w.token = w.organization("acme")
	return w
}

const connectionPassword = "the password of an owner"

func (w *connectionWorld) organization(slug string) (authz.Subject, string) {
	w.Helper()
	email := slug + "@example.test"
	created, err := w.svc.CreateTenant(w.ctx, identity.CreateTenantInput{Slug: slug, Name: slug, OwnerName: "Owner", OwnerEmail: email})
	mustIdentity(w.T, err)
	_, err = w.svc.CompleteAccountPasswordSetup(w.ctx, created.Setup.Token, connectionPassword)
	mustIdentity(w.T, err)
	_, session, err := w.svc.AccountPasswordLogin(w.ctx, created.TenantID, identitybiz.PasswordLoginInput{Login: email, Password: connectionPassword})
	mustIdentity(w.T, err)
	owner, err := authz.NewMemberSubject(created.TenantID, created.MemberID)
	mustIdentity(w.T, err)
	return owner, session.Token
}

func (w *connectionWorld) draft(owner authz.Subject, token string) identitybiz.IdentityConnection {
	w.Helper()
	secret := w.provider.Secret
	item, err := w.svc.CreateIdentityConnection(w.ctx, owner, "create", token, identitybiz.IdentityConnectionInput{
		Name: "Company", Issuer: w.provider.URL, ClientID: "aster", ClientSecret: &secret})
	mustIdentity(w.T, err)
	return item
}

func (w *connectionWorld) active(owner authz.Subject, token string) identitybiz.IdentityConnection {
	w.Helper()
	item := w.draft(owner, token)
	start, err := w.svc.StartConnectionTest(w.ctx, owner, token, item.ID, connectionOrigin)
	mustIdentity(w.T, err)
	outcome, err := w.finish(owner.TenantID(), item.ID, start, "the owner", nil)
	mustIdentity(w.T, err)
	if outcome.Purpose != "test" || outcome.Session != nil {
		w.Fatalf("test outcome %+v", outcome)
	}
	item, err = w.svc.SetIdentityConnectionActive(w.ctx, owner, "activate", token, item.ID, true)
	mustIdentity(w.T, err)
	return item
}

func (w *connectionWorld) back(start identitybiz.ConnectionStart, subject string, claims map[string]any) identitybiz.ConnectionReturn {
	w.Helper()
	state, code := w.provider.Authorize(w.T, start.URL, subject, claims)
	return identitybiz.ConnectionReturn{State: state, Code: code, BrowserToken: start.BrowserToken}
}

func (w *connectionWorld) finish(tenantID, connectionID string, start identitybiz.ConnectionStart, subject string, claims map[string]any) (identitybiz.ConnectionOutcome, error) {
	w.Helper()
	return w.svc.CompleteConnection(w.ctx, tenantID, connectionID, connectionOrigin, "complete", w.back(start, subject, claims))
}

func (w *connectionWorld) signIn(tenantID, connectionID, subject string, claims map[string]any) (*identitybiz.MemberSessionCredential, error) {
	w.Helper()
	start, err := w.svc.StartConnectionSignIn(w.ctx, tenantID, connectionID, connectionOrigin)
	mustIdentity(w.T, err)
	outcome, err := w.finish(tenantID, connectionID, start, subject, claims)
	return outcome.Session, err
}

func (w *connectionWorld) policy(owner authz.Subject, token string, password bool, join string, hours int) {
	w.Helper()
	before, err := w.svc.SignInPolicy(w.ctx, owner)
	mustIdentity(w.T, err)
	_, err = w.svc.UpdateSignInPolicy(w.ctx, owner, "policy", token, identitybiz.SignInPolicyInput{
		PasswordEnabled: password, JoinMode: join, SessionHours: hours, ExpectedRevision: before.Revision})
	mustIdentity(w.T, err)
}

func TestOrganizationSignInCreatesMembersOnPostgres(t *testing.T) {
	w := newConnectionWorld(t)
	tenant := w.owner.TenantID()
	connection := w.active(w.owner, w.token)
	ada := map[string]any{"name": "Ada", "email": "ada@example.test", "email_verified": true}

	_, err := w.signIn(tenant, connection.ID, "ada", ada)
	requireIdentityError(t, err, http.StatusForbidden, "identity_not_linked")
	w.policy(w.owner, w.token, true, identitybiz.JoinSSO, 24)

	first, err := w.signIn(tenant, connection.ID, "ada", ada)
	mustIdentity(t, err)
	if first.Name != "Ada" || first.TenantAdmin || first.RenewableUntil.Sub(first.AuthenticatedAt) != 24*time.Hour {
		t.Fatalf("new member session %+v", first)
	}
	second, err := w.signIn(tenant, connection.ID, "ada", map[string]any{"name": "Another name", "email": "acme@example.test"})
	mustIdentity(t, err)
	if second.MemberID != first.MemberID || second.Name != "Ada" {
		t.Fatalf("the same subject became %+v", second)
	}

	// An address never decides who a person is.
	for name, email := range map[string]string{"account contact": "ACME@example.test", "work address": "ada@example.test"} {
		_, err = w.signIn(tenant, connection.ID, "somebody else: "+name, map[string]any{"email": email, "email_verified": true})
		requireIdentityError(t, err, http.StatusForbidden, "identity_link_required")
	}

	var workEmail sql.NullString
	unverified, err := w.signIn(tenant, connection.ID, "grace", map[string]any{"name": "Grace", "email": "grace@example.test"})
	mustIdentity(t, err)
	mustIdentity(t, w.db.QueryRowContext(w.ctx, `SELECT work_email FROM tenant_members WHERE (tenant_id,id)=($1,$2)`, tenant, unverified.MemberID).Scan(&workEmail))
	if workEmail.Valid {
		t.Fatalf("an unverified address was stored: %q", workEmail.String)
	}

	// The same subject of another organization is another person.
	otherOwner, otherToken := w.organization("other")
	other := w.active(otherOwner, otherToken)
	w.policy(otherOwner, otherToken, true, identitybiz.JoinSSO, 24)
	elsewhere, err := w.signIn(otherOwner.TenantID(), other.ID, "ada", ada)
	mustIdentity(t, err)
	if elsewhere.MemberID == first.MemberID || elsewhere.UserID == first.UserID || elsewhere.TenantID != otherOwner.TenantID() {
		t.Fatalf("organizations share a person: %+v", elsewhere)
	}

	execIdentity(t, w.ctx, w.db, `UPDATE tenant_members SET disabled_at=clock_timestamp(),updated_at=clock_timestamp() WHERE (tenant_id,id)=($1,$2)`, tenant, first.MemberID)
	_, err = w.signIn(tenant, connection.ID, "ada", ada)
	requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
}

func TestOrganizationSignInBelongsToOneBrowserAndOneUseOnPostgres(t *testing.T) {
	w := newConnectionWorld(t)
	tenant := w.owner.TenantID()
	connection := w.active(w.owner, w.token)
	second := w.active(w.owner, w.token)
	otherOwner, _ := w.organization("other")
	w.policy(w.owner, w.token, true, identitybiz.JoinSSO, 168)
	start := func() identitybiz.ConnectionStart {
		t.Helper()
		result, err := w.svc.StartConnectionSignIn(w.ctx, tenant, connection.ID, connectionOrigin)
		mustIdentity(t, err)
		return result
	}
	refuse := func(tenantID, connectionID string, input identitybiz.ConnectionReturn, code string) {
		t.Helper()
		_, err := w.svc.CompleteConnection(w.ctx, tenantID, connectionID, connectionOrigin, "refuse", input)
		requireIdentityError(t, err, http.StatusUnauthorized, code)
	}

	input := w.back(start(), "ada", nil)
	changed := input
	changed.BrowserToken = start().BrowserToken
	refuse(tenant, connection.ID, changed, "invalid_connection_sign_in")
	refuse(tenant, second.ID, input, "invalid_connection_sign_in")
	refuse(otherOwner.TenantID(), connection.ID, input, "invalid_connection_sign_in")
	outcome, err := w.svc.CompleteConnection(w.ctx, tenant, connection.ID, connectionOrigin, "complete", input)
	mustIdentity(t, err)
	refuse(tenant, connection.ID, input, "invalid_connection_sign_in")

	// The two services of one organization do not share subjects.
	another, err := w.signIn(tenant, second.ID, "ada", nil)
	mustIdentity(t, err)
	if another.MemberID == outcome.Session.MemberID {
		t.Fatal("two connections share a subject")
	}

	expired := w.back(start(), "ada", nil)
	execIdentity(t, w.ctx, w.db, `UPDATE connection_sign_ins SET expires_at=clock_timestamp()`)
	refuse(tenant, connection.ID, expired, "invalid_connection_sign_in")
	_, err = w.svc.CleanupExpiredMemberSessions(w.ctx)
	mustIdentity(t, err)
	var left int
	mustIdentity(t, w.db.QueryRowContext(w.ctx, `SELECT count(*) FROM connection_sign_ins`).Scan(&left))
	if left != 0 {
		t.Fatalf("%d expired redirects remain", left)
	}

	// A failure uses the redirect as well, and owners see the reason.
	denied := w.back(start(), "ada", nil)
	denied.Code, denied.Error = "", "access_denied"
	refuse(tenant, connection.ID, denied, "identity_provider_failed")
	denied.Code = "another code"
	refuse(tenant, connection.ID, denied, "invalid_connection_sign_in")
	shown, err := w.svc.IdentityConnection(w.ctx, w.owner, connection.ID)
	mustIdentity(t, err)
	if shown.LastFailure != "the sign-in service returned no code: access_denied" {
		t.Fatalf("last failure %q", shown.LastFailure)
	}

	w.provider.Close()
	_, err = w.svc.StartConnectionSignIn(w.ctx, tenant, connection.ID, connectionOrigin)
	mustIdentity(t, err) // The discovery document is cached.
	fresh := identity.NewService(platformdb.NewTxManager(w.db), w.secrets(), identity.WithOIDCClient(w.provider.Client()))
	_, err = fresh.StartConnectionSignIn(w.ctx, tenant, connection.ID, connectionOrigin)
	requireIdentityError(t, err, http.StatusConflict, "identity_provider_unavailable")
}

func (w *connectionWorld) secrets() identity.Option {
	w.Helper()
	secrets, err := identity.NewSecrets(make([]byte, 32))
	mustIdentity(w.T, err)
	return identity.WithSecrets(secrets)
}

func TestIdentityConnectionConfigurationOnPostgres(t *testing.T) {
	w := newConnectionWorld(t)
	tenant := w.owner.TenantID()
	item := w.draft(w.owner, w.token)
	if item.Status != "draft" || item.Tested || !item.HasSecret || item.Revision != 1 {
		t.Fatalf("draft %+v", item)
	}
	var sealed []byte
	mustIdentity(t, w.db.QueryRowContext(w.ctx, `SELECT secret_sealed FROM identity_connections WHERE id=$1`, item.ID).Scan(&sealed))
	if len(sealed) == 0 || string(sealed) == w.provider.Secret {
		t.Fatal("the secret is not sealed")
	}
	activate := func(active bool) (identitybiz.IdentityConnection, error) {
		return w.svc.SetIdentityConnectionActive(w.ctx, w.owner, "activate", w.token, item.ID, active)
	}
	_, err := activate(true)
	requireIdentityError(t, err, http.StatusConflict, "identity_connection_not_tested")
	_, err = w.svc.StartConnectionSignIn(w.ctx, tenant, item.ID, connectionOrigin)
	requireIdentityError(t, err, http.StatusNotFound, "identity_connection_not_found")

	change := func(edit func(*identitybiz.IdentityConnectionInput)) (identitybiz.IdentityConnection, error) {
		t.Helper()
		current, err := w.svc.IdentityConnection(w.ctx, w.owner, item.ID)
		mustIdentity(t, err)
		input := identitybiz.IdentityConnectionInput{Name: current.Name, Issuer: current.Issuer, ClientID: current.ClientID, ExpectedRevision: current.Revision}
		edit(&input)
		return w.svc.UpdateIdentityConnection(w.ctx, w.owner, "update", w.token, item.ID, input)
	}
	// A change during a test makes the test worthless.
	start, err := w.svc.StartConnectionTest(w.ctx, w.owner, w.token, item.ID, connectionOrigin)
	mustIdentity(t, err)
	_, err = change(func(input *identitybiz.IdentityConnectionInput) { input.Name = "Renamed" })
	mustIdentity(t, err)
	_, err = w.finish(tenant, item.ID, start, "the owner", nil)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_connection_sign_in")

	start, err = w.svc.StartConnectionTest(w.ctx, w.owner, w.token, item.ID, connectionOrigin)
	mustIdentity(t, err)
	_, err = w.finish(tenant, item.ID, start, "the owner", nil)
	mustIdentity(t, err)
	renamed, err := change(func(input *identitybiz.IdentityConnectionInput) { input.Name = "Company" })
	mustIdentity(t, err)
	if !renamed.Tested || renamed.Revision != 3 {
		t.Fatalf("a new name needs no new test: %+v", renamed)
	}
	_, err = activate(true)
	mustIdentity(t, err)
	_, err = change(func(input *identitybiz.IdentityConnectionInput) { input.ClientID = "another" })
	requireIdentityError(t, err, http.StatusConflict, "identity_connection_in_use")
	_, err = change(func(input *identitybiz.IdentityConnectionInput) { input.ExpectedRevision-- })
	requireIdentityError(t, err, http.StatusConflict, "stale_identity_connection")

	methods, err := w.svc.SignInMethods(w.ctx, tenant)
	mustIdentity(t, err)
	if !methods.Password || len(methods.Connections) != 1 || methods.Connections[0].ID != item.ID {
		t.Fatalf("sign-in methods %+v", methods)
	}

	requireIdentityError(t, w.svc.DeleteIdentityConnection(w.ctx, w.owner, "delete", w.token, item.ID), http.StatusConflict, "identity_connection_in_use")
	_, err = activate(false)
	mustIdentity(t, err)
	mustIdentity(t, w.svc.DeleteIdentityConnection(w.ctx, w.owner, "delete", w.token, item.ID))

	// Other organizations and sessions that are not recent change nothing.
	kept := w.draft(w.owner, w.token)
	otherOwner, otherToken := w.organization("other")
	_, err = w.svc.IdentityConnection(w.ctx, otherOwner, kept.ID)
	requireIdentityError(t, err, http.StatusNotFound, "identity_connection_not_found")
	requireIdentityError(t, w.svc.DeleteIdentityConnection(w.ctx, otherOwner, "delete", otherToken, kept.ID), http.StatusNotFound, "identity_connection_not_found")
	execIdentity(t, w.ctx, w.db, `UPDATE member_sessions SET authenticated_at=authenticated_at-interval '16 minutes',created_at=created_at-interval '16 minutes' WHERE tenant_id=$1`, tenant)
	requireIdentityError(t, w.svc.DeleteIdentityConnection(w.ctx, w.owner, "delete", w.token, kept.ID), http.StatusForbidden, "recent_authentication_required")

	without := identity.NewService(platformdb.NewTxManager(w.db))
	_, err = without.CreateIdentityConnection(w.ctx, w.owner, "create", w.token, identitybiz.IdentityConnectionInput{})
	requireIdentityError(t, err, http.StatusConflict, "identity_key_not_configured")
}

func TestSignInPolicyOnPostgres(t *testing.T) {
	w := newConnectionWorld(t)
	tenant := w.owner.TenantID()
	member, err := w.svc.CreateTenantMember(w.ctx, w.owner, "member", identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindHuman, Name: "Member", Login: "member"})
	mustIdentity(t, err)
	setup, err := w.svc.IssuePasswordSetup(w.ctx, w.owner, member.ID)
	mustIdentity(t, err)
	_, err = w.svc.CompleteMemberPasswordSetup(w.ctx, tenant, setup.Token, connectionPassword)
	mustIdentity(t, err)
	login := func() (identitybiz.MemberSessionCredential, error) {
		return w.svc.PasswordLogin(w.ctx, tenant, identitybiz.PasswordLoginInput{Login: "member", Password: connectionPassword})
	}
	before, err := login()
	mustIdentity(t, err)
	subject, err := authz.NewMemberSubject(tenant, member.ID)
	mustIdentity(t, err)

	off := identitybiz.SignInPolicyInput{JoinMode: identitybiz.JoinInviteOnly, SessionHours: 1}
	_, err = w.svc.UpdateSignInPolicy(w.ctx, w.owner, "policy", w.token, off)
	requireIdentityError(t, err, http.StatusConflict, "sign_in_method_required")
	_, err = w.svc.SignInPolicy(w.ctx, subject)
	if !errs.HasCode(err, "tenant_owner_required") {
		t.Fatalf("a member read the policy: %v", err)
	}
	connection := w.active(w.owner, w.token)

	// The member links the service, then passwords are switched off.
	start, err := w.svc.StartIdentityLink(w.ctx, subject, connection.ID, connectionOrigin)
	mustIdentity(t, err)
	outcome, err := w.finish(tenant, connection.ID, start, "member", nil)
	mustIdentity(t, err)
	if outcome.Purpose != "link" || outcome.Session != nil {
		t.Fatalf("link outcome %+v", outcome)
	}
	start, err = w.svc.StartIdentityLink(w.ctx, w.owner, connection.ID, connectionOrigin)
	mustIdentity(t, err)
	_, err = w.finish(tenant, connection.ID, start, "member", nil)
	requireIdentityError(t, err, http.StatusConflict, "identity_already_linked")
	w.policy(w.owner, w.token, false, identitybiz.JoinInviteOnly, 1)

	_, err = login()
	requireIdentityError(t, err, http.StatusForbidden, "password_sign_in_disabled")
	account, session, err := w.svc.AccountPasswordLogin(w.ctx, tenant, identitybiz.PasswordLoginInput{Login: "acme@example.test", Password: connectionPassword})
	mustIdentity(t, err)
	if account.Token == "" || session == nil {
		t.Fatal("an owner has to get in without the service")
	}
	linked, err := w.signIn(tenant, connection.ID, "member", nil)
	mustIdentity(t, err)
	if linked.MemberID != member.ID || linked.ExpiresAt.Sub(linked.AuthenticatedAt) != time.Hour {
		t.Fatalf("session of the linked member %+v", linked)
	}
	_, err = w.svc.SetIdentityConnectionActive(w.ctx, w.owner, "disable", w.token, connection.ID, false)
	requireIdentityError(t, err, http.StatusConflict, "sign_in_method_required")

	// The new limit reaches an open session at its next renewal.
	execIdentity(t, w.ctx, w.db, `UPDATE member_sessions SET authenticated_at=authenticated_at-interval '2 hours',created_at=created_at-interval '2 hours' WHERE (tenant_id,member_id)=($1,$2) AND method<>'oidc'`, tenant, member.ID)
	if _, err = w.svc.RenewMemberSession(w.ctx, tenant, before.Token); err == nil {
		t.Fatal("a session outlived the limit of the organization")
	}
	if _, err = w.svc.ResolveMemberSession(w.ctx, tenant, before.Token); err == nil {
		t.Fatal("the renewal did not end the session")
	}

	links, err := w.svc.IdentityLinks(w.ctx, subject)
	mustIdentity(t, err)
	if len(links) != 1 || links[0].ConnectionID != connection.ID {
		t.Fatalf("links %+v", links)
	}
	w.policy(w.owner, w.token, true, identitybiz.JoinInviteOnly, 168)
	mustIdentity(t, w.svc.RemoveIdentityLink(w.ctx, subject, "unlink", connection.ID))
	_, err = w.svc.ResolveMemberSession(w.ctx, tenant, linked.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	requireIdentityError(t, w.svc.RemoveIdentityLink(w.ctx, subject, "unlink", connection.ID), http.StatusNotFound, "identity_link_not_found")

	// Disabling a service ends the sessions that it opened.
	w.policy(w.owner, w.token, true, identitybiz.JoinSSO, 168)
	person, err := w.signIn(tenant, connection.ID, "new person", map[string]any{"name": "New"})
	mustIdentity(t, err)
	newcomer, err := authz.NewMemberSubject(tenant, person.MemberID)
	mustIdentity(t, err)
	requireIdentityError(t, w.svc.RemoveIdentityLink(w.ctx, newcomer, "unlink", connection.ID), http.StatusConflict, "last_sign_in_method")
	_, err = w.svc.SetIdentityConnectionActive(w.ctx, w.owner, "disable", w.token, connection.ID, false)
	mustIdentity(t, err)
	_, err = w.svc.ResolveMemberSession(w.ctx, tenant, person.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
}

func TestConnectionCallbackAddressOnPostgres(t *testing.T) {
	w := newConnectionWorld(t)
	connection := w.active(w.owner, w.token)
	start, err := w.svc.StartConnectionSignIn(w.ctx, w.owner.TenantID(), connection.ID, connectionOrigin)
	mustIdentity(t, err)
	address, err := url.Parse(start.URL)
	mustIdentity(t, err)
	if got, want := address.Query().Get("redirect_uri"), connectionOrigin+"/open/v1/auth/connections/"+connection.ID+"/callback"; got != want {
		t.Fatalf("callback %q, want %q", got, want)
	}
	if got := address.Query().Get("scope"); got != "openid profile email" {
		t.Fatalf("scope %q", got)
	}
}
