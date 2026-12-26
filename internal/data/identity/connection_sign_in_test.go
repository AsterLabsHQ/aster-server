package identity_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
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

type fakeTXTResolver struct {
	mu      sync.Mutex
	records map[string][]string
	err     error
	onCall  func(ctx context.Context, name string)
}

func (r *fakeTXTResolver) LookupTXT(ctx context.Context, name string) ([]string, error) {
	r.mu.Lock()
	hook := r.onCall
	r.mu.Unlock()
	if hook != nil {
		hook(ctx, name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	return slices.Clone(r.records[name]), nil
}

func (r *fakeTXTResolver) set(name string, values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.records == nil {
		r.records = map[string][]string{}
	}
	r.records[name] = slices.Clone(values)
}

func (r *fakeTXTResolver) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func newConnectionWorldWithResolver(t *testing.T, resolver identitybiz.TXTResolver) *connectionWorld {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	w := &connectionWorld{T: t, ctx: ctx, db: openIdentityTestDB(t, ctx), provider: identity.NewProviderFixture(t)}
	secrets, err := identity.NewSecrets(make([]byte, 32))
	mustIdentity(t, err)
	w.svc = identity.NewService(platformdb.NewTxManager(w.db),
		identity.WithSecrets(secrets),
		identity.WithOIDCClient(w.provider.Client()),
		identity.WithTXTResolver(resolver),
	)
	w.owner, w.token = w.organization("acme")
	return w
}

func TestTenantDomainsOnPostgres(t *testing.T) {
	resolver := &fakeTXTResolver{}
	w := newConnectionWorldWithResolver(t, resolver)
	otherOwner, otherToken := w.organization("other")

	member, err := w.svc.CreateTenantMember(w.ctx, w.owner, "member", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Member", Login: "domain-member",
	})
	mustIdentity(t, err)
	setup, err := w.svc.IssuePasswordSetup(w.ctx, w.owner, member.ID)
	mustIdentity(t, err)
	memberSession, err := w.svc.CompleteMemberPasswordSetup(w.ctx, w.owner.TenantID(), setup.Token, connectionPassword)
	mustIdentity(t, err)
	memberSubj, err := authz.NewMemberSubject(w.owner.TenantID(), member.ID)
	mustIdentity(t, err)

	// Non-owners cannot list or manage domains.
	_, err = w.svc.TenantDomains(w.ctx, memberSubj)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_owner_required")
	_, err = w.svc.CreateTenantDomain(w.ctx, memberSubj, "d-member", memberSession.Token, "acme.example")
	requireIdentityError(t, err, http.StatusForbidden, "tenant_owner_required")

	// Invalid domains are rejected before persistence.
	for _, bad := range []string{"", "localhost", "com", "127.0.0.1", "::1", "bad..example", "bücher.example", "foo.123"} {
		_, err = w.svc.CreateTenantDomain(w.ctx, w.owner, "d-bad", w.token, bad)
		requireIdentityError(t, err, http.StatusBadRequest, "invalid_domain")
	}

	// Normalization, punycode acceptance, and duplicate check.
	created, err := w.svc.CreateTenantDomain(w.ctx, w.owner, "d-create", w.token, "  ACME.Example  ")
	mustIdentity(t, err)
	if created.Domain != "acme.example" || created.RecordName != "_aster-challenge.acme.example" ||
		created.VerifiedAt != nil || created.LastCheckedAt != nil {
		t.Fatalf("unexpected created domain: %+v", created)
	}
	_, err = w.svc.CreateTenantDomain(w.ctx, w.owner, "d-dup", w.token, "acme.example")
	requireIdentityError(t, err, http.StatusConflict, "domain_exists")

	puny, err := w.svc.CreateTenantDomain(w.ctx, w.owner, "d-puny", w.token, "XN--BCHER-KVA.Example")
	mustIdentity(t, err)
	if puny.Domain != "xn--bcher-kva.example" {
		t.Fatalf("unexpected punycode domain: %+v", puny)
	}

	// Foreign owner cannot verify or delete another organization's domain.
	_, err = w.svc.VerifyTenantDomain(w.ctx, otherOwner, "d-foreign-v", otherToken, "acme.example")
	requireIdentityError(t, err, http.StatusNotFound, "domain_not_found")
	err = w.svc.DeleteTenantDomain(w.ctx, otherOwner, "d-foreign-d", otherToken, "acme.example")
	requireIdentityError(t, err, http.StatusNotFound, "domain_not_found")

	// Lookup failure returns 503 and enforces the 10-second rate limit.
	resolver.setErr(errors.New("temporary dns failure"))
	_, err = w.svc.VerifyTenantDomain(w.ctx, w.owner, "d-fail", w.token, "acme.example")
	requireIdentityError(t, err, http.StatusServiceUnavailable, "domain_lookup_failed")
	_, err = w.svc.VerifyTenantDomain(w.ctx, w.owner, "d-soon", w.token, "acme.example")
	requireIdentityError(t, err, http.StatusTooManyRequests, "domain_check_too_soon")

	// NXDOMAIN and mismatched TXT record both return 409 domain_not_verified.
	execIdentity(t, w.ctx, w.db, `UPDATE tenant_domains SET last_checked_at=statement_timestamp()-interval '11 seconds' WHERE domain='acme.example'`)
	resolver.setErr(&net.DNSError{Err: "no such host", Name: created.RecordName, IsNotFound: true})
	_, err = w.svc.VerifyTenantDomain(w.ctx, w.owner, "d-nx", w.token, "acme.example")
	requireIdentityError(t, err, http.StatusConflict, "domain_not_verified")

	execIdentity(t, w.ctx, w.db, `UPDATE tenant_domains SET last_checked_at=statement_timestamp()-interval '11 seconds' WHERE domain='acme.example'`)
	resolver.setErr(nil)
	resolver.set(created.RecordName, "aster-verify=wrong")
	_, err = w.svc.VerifyTenantDomain(w.ctx, w.owner, "d-wrong", w.token, "acme.example")
	requireIdentityError(t, err, http.StatusConflict, "domain_not_verified")

	// Matching TXT record verifies the domain; another org then sees domain_taken.
	execIdentity(t, w.ctx, w.db, `UPDATE tenant_domains SET last_checked_at=statement_timestamp()-interval '11 seconds' WHERE domain='acme.example'`)
	resolver.set(created.RecordName, created.RecordValue)
	verified, err := w.svc.VerifyTenantDomain(w.ctx, w.owner, "d-ok", w.token, "acme.example")
	mustIdentity(t, err)
	if verified.VerifiedAt == nil || verified.LastCheckedAt == nil {
		t.Fatalf("expected verified timestamps: %+v", verified)
	}
	_, err = w.svc.CreateTenantDomain(w.ctx, otherOwner, "d-taken", otherToken, "acme.example")
	requireIdentityError(t, err, http.StatusConflict, "domain_taken")

	// Two organizations can hold the same pending domain, and parallel
	// verifications admit exactly one winner and refuse the other with domain_taken.
	pendingA, err := w.svc.CreateTenantDomain(w.ctx, w.owner, "d-race-a", w.token, "race.example")
	mustIdentity(t, err)
	pendingB, err := w.svc.CreateTenantDomain(w.ctx, otherOwner, "d-race-b", otherToken, "race.example")
	mustIdentity(t, err)
	resolver.set(pendingA.RecordName, pendingA.RecordValue, pendingB.RecordValue)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	resolver.mu.Lock()
	resolver.onCall = func(_ context.Context, name string) {
		if name == pendingA.RecordName {
			entered <- struct{}{}
			<-release
		}
	}
	resolver.mu.Unlock()
	type verifyResult struct {
		domain identitybiz.TenantDomain
		err    error
	}
	results := make(chan verifyResult, 2)
	go func() {
		d, err := w.svc.VerifyTenantDomain(w.ctx, w.owner, "d-race-va", w.token, "race.example")
		results <- verifyResult{d, err}
	}()
	go func() {
		d, err := w.svc.VerifyTenantDomain(w.ctx, otherOwner, "d-race-vb", otherToken, "race.example")
		results <- verifyResult{d, err}
	}()
	<-entered
	<-entered
	close(release)
	resolver.mu.Lock()
	resolver.onCall = nil
	resolver.mu.Unlock()
	winners, taken := 0, 0
	for range 2 {
		res := <-results
		if res.err == nil {
			if res.domain.VerifiedAt == nil {
				t.Fatalf("winner missing verifiedAt: %+v", res.domain)
			}
			winners++
		} else {
			requireIdentityError(t, res.err, http.StatusConflict, "domain_taken")
			taken++
		}
	}
	if winners != 1 || taken != 1 {
		t.Fatalf("parallel verify winners=%d taken=%d, want 1 and 1", winners, taken)
	}

	// Delete removes the domain; 20-domain limit is enforced.
	mustIdentity(t, w.svc.DeleteTenantDomain(w.ctx, w.owner, "d-del-puny", w.token, "xn--bcher-kva.example"))
	mustIdentity(t, w.svc.DeleteTenantDomain(w.ctx, w.owner, "d-del-race", w.token, "race.example"))
	for i := range 19 {
		_, err = w.svc.CreateTenantDomain(w.ctx, w.owner, "d-fill", w.token, fmt.Sprintf("d%d.example", i))
		mustIdentity(t, err)
	}
	_, err = w.svc.CreateTenantDomain(w.ctx, w.owner, "d-limit", w.token, "overflow.example")
	requireIdentityError(t, err, http.StatusConflict, "domain_limit_reached")
	listed, err := w.svc.TenantDomains(w.ctx, w.owner)
	mustIdentity(t, err)
	if len(listed) != 20 {
		t.Fatalf("expected 20 domains, got %d", len(listed))
	}
}

func TestEnforcedSignInPolicyAndAutoLinkOnPostgres(t *testing.T) {
	resolver := &fakeTXTResolver{}
	w := newConnectionWorldWithResolver(t, resolver)
	tenant := w.owner.TenantID()

	// Verify corporate domain acme.example for automatic managed-account linking.
	dom, err := w.svc.CreateTenantDomain(w.ctx, w.owner, "dom-create", w.token, "acme.example")
	mustIdentity(t, err)
	resolver.set(dom.RecordName, dom.RecordValue)
	_, err = w.svc.VerifyTenantDomain(w.ctx, w.owner, "dom-verify", w.token, "acme.example")
	mustIdentity(t, err)

	conn := w.active(w.owner, w.token)

	// Provision a managed member with a work email in the verified domain.
	managed, err := w.svc.CreateTenantMember(w.ctx, w.owner, "m-create", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Managed User", Login: "managed-user",
	})
	mustIdentity(t, err)
	workEmail := "managed@acme.example"
	_, err = w.svc.UpdateTenantMemberProfile(w.ctx, w.owner, "m-email", managed.ID, identitybiz.UpdateTenantMemberProfileInput{
		Revision: managed.Revision,
		Profile:  &identitybiz.TenantMemberProfile{Name: &managed.Name, WorkEmail: &workEmail},
	})
	mustIdentity(t, err)
	managedSetup, err := w.svc.IssuePasswordSetup(w.ctx, w.owner, managed.ID)
	mustIdentity(t, err)
	managedPwdSession, err := w.svc.CompleteMemberPasswordSetup(w.ctx, tenant, managedSetup.Token, connectionPassword)
	mustIdentity(t, err)

	// Unverified email does NOT auto-link.
	_, err = w.signIn(tenant, conn.ID, "sub-unverified", map[string]any{"email": "managed@acme.example", "email_verified": false})
	requireIdentityError(t, err, http.StatusForbidden, "identity_not_linked")

	// Verified email in verified domain auto-links the managed account.
	autoLinked, err := w.signIn(tenant, conn.ID, "sub-managed", map[string]any{"email": "MANAGED@acme.example", "email_verified": true})
	mustIdentity(t, err)
	if autoLinked.MemberID != managed.ID {
		t.Fatalf("auto-link bound to %q, want %q", autoLinked.MemberID, managed.ID)
	}

	// Personal accounts NEVER auto-link, even with a verified email in the verified domain.
	personalEmail := "owner@acme.example"
	execIdentity(t, w.ctx, w.db, `UPDATE tenant_members SET work_email=$3 WHERE (tenant_id,id)=($1,$2)`, tenant, w.owner.MemberID(), personalEmail)
	execIdentity(t, w.ctx, w.db, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
		SELECT user_id,'email',$3,statement_timestamp() FROM tenant_members WHERE (tenant_id,id)=($1,$2)`, tenant, w.owner.MemberID(), personalEmail)
	_, err = w.signIn(tenant, conn.ID, "sub-personal-attempt", map[string]any{"email": personalEmail, "email_verified": true})
	requireIdentityError(t, err, http.StatusForbidden, "identity_not_linked")

	// Without a configured mail/secrets key, ssoRequired is refused with identity_key_not_configured.
	noSecretsSvc := identity.NewService(platformdb.NewTxManager(w.db))
	_, err = noSecretsSvc.UpdateSignInPolicy(w.ctx, w.owner, "p-nosec", w.token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, SSORequired: true, EmergencyMemberIDs: []string{w.owner.MemberID()},
	})
	requireIdentityError(t, err, http.StatusConflict, "identity_key_not_configured")

	// Emergency owner must be an active personal-account owner with password and verified email.
	_, err = w.svc.UpdateSignInPolicy(w.ctx, w.owner, "p-bad-eo", w.token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, EmergencyMemberIDs: []string{managed.ID},
	})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_emergency_owner")

	// Missing ready connection -> sso_connection_not_ready.
	_, err = w.svc.SetIdentityConnectionActive(w.ctx, w.owner, "c-disable", w.token, conn.ID, false)
	mustIdentity(t, err)
	_, err = w.svc.UpdateSignInPolicy(w.ctx, w.owner, "p-noconn", w.token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, SSORequired: true, EmergencyMemberIDs: []string{w.owner.MemberID()},
	})
	requireIdentityError(t, err, http.StatusConflict, "sso_connection_not_ready")

	// Re-activate connection. Linking without signing in -> sso_owner_not_linked.
	_, err = w.svc.SetIdentityConnectionActive(w.ctx, w.owner, "c-enable", w.token, conn.ID, true)
	mustIdentity(t, err)
	linkStart, err := w.svc.StartIdentityLink(w.ctx, w.owner, conn.ID, connectionOrigin)
	mustIdentity(t, err)
	_, err = w.finish(tenant, conn.ID, linkStart, "owner-sub", nil)
	mustIdentity(t, err)
	_, err = w.svc.UpdateSignInPolicy(w.ctx, w.owner, "p-nolast", w.token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, SSORequired: true, EmergencyMemberIDs: []string{w.owner.MemberID()},
	})
	requireIdentityError(t, err, http.StatusConflict, "sso_owner_not_linked")

	// Owner signs in with the active connection, then missing emergency owner -> emergency_owner_required.
	ownerOIDCSession, err := w.signIn(tenant, conn.ID, "owner-sub", nil)
	mustIdentity(t, err)
	_, err = w.svc.UpdateSignInPolicy(w.ctx, w.owner, "p-noeo", ownerOIDCSession.Token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, SSORequired: true,
	})
	requireIdentityError(t, err, http.StatusConflict, "emergency_owner_required")

	// Disabling the connection ended the session of the linked member.
	_, err = w.svc.ResolveMemberSession(w.ctx, tenant, autoLinked.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	autoLinked, err = w.signIn(tenant, conn.ID, "sub-managed", nil)
	mustIdentity(t, err)

	// Switching ssoRequired on succeeds and revokes non-OIDC sessions while keeping OIDC sessions.
	policy, err := w.svc.UpdateSignInPolicy(w.ctx, w.owner, "p-on", ownerOIDCSession.Token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, SSORequired: true,
		EmergencyMemberIDs: []string{w.owner.MemberID()},
	})
	mustIdentity(t, err)
	if !policy.SSORequired || len(policy.EmergencyMemberIDs) != 1 || policy.EmergencyMemberIDs[0] != w.owner.MemberID() {
		t.Fatalf("unexpected policy: %+v", policy)
	}
	_, err = w.svc.ResolveMemberSession(w.ctx, tenant, managedPwdSession.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = w.svc.ResolveMemberSession(w.ctx, tenant, w.token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = w.svc.ResolveMemberSession(w.ctx, tenant, ownerOIDCSession.Token)
	mustIdentity(t, err)
	_, err = w.svc.ResolveMemberSession(w.ctx, tenant, autoLinked.Token)
	mustIdentity(t, err)

	// Every non-OIDC sign-in method is refused with 403 sso_required, for owners too.
	_, err = w.svc.PasswordLogin(w.ctx, tenant, identitybiz.PasswordLoginInput{Login: "acme@example.test", Password: connectionPassword})
	requireIdentityError(t, err, http.StatusForbidden, "sso_required")
	_, err = w.svc.PasswordLogin(w.ctx, tenant, identitybiz.PasswordLoginInput{Login: "managed-user", Password: connectionPassword})
	requireIdentityError(t, err, http.StatusForbidden, "sso_required")
	reSetup, err := w.svc.IssuePasswordSetup(w.ctx, w.owner, managed.ID)
	mustIdentity(t, err)
	_, err = w.svc.CompleteMemberPasswordSetup(w.ctx, tenant, reSetup.Token, "another valid password")
	requireIdentityError(t, err, http.StatusForbidden, "sso_required")

	// Code login still opens account center, withholds member session, and ticket fails with sso_required.
	sender := &captureMailSender{}
	codeChallenge, err := w.svc.RequestVerificationCode(w.ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: "acme@example.test",
	})
	mustIdentity(t, err)
	codeMail := deliverVerificationCode(t, w.ctx, w.svc, sender)
	codeAccount, codeMember, err := w.svc.AccountCodeLogin(w.ctx, tenant, codeChallenge.ChallengeID, codeMail.code, codeChallenge.BrowserToken)
	mustIdentity(t, err)
	if codeAccount.Token == "" || codeMember != nil {
		t.Fatalf("code login should withhold member session under ssoRequired: member=%+v", codeMember)
	}
	codeStart, err := w.svc.StartSignIn(w.ctx, tenant)
	mustIdentity(t, err)
	_, _, err = w.svc.IssueSignInTicket(w.ctx, codeAccount.Token, identitybiz.SignInTicketInput{State: codeStart.State})
	requireIdentityError(t, err, http.StatusForbidden, "sso_required")

	// Active connection sign-in is still accepted.
	_, err = w.signIn(tenant, conn.ID, "sub-managed", nil)
	mustIdentity(t, err)

	// Last ready connection cannot be disabled under ssoRequired.
	_, err = w.svc.SetIdentityConnectionActive(w.ctx, w.owner, "c-disable-last", ownerOIDCSession.Token, conn.ID, false)
	requireIdentityError(t, err, http.StatusConflict, "sso_connection_required")

	// Add a second owner (non-emergency) so last_tenant_owner does not mask emergency_owner_required.
	secondOwnerEmail := "second-owner@example.test"
	secondUserID := seedPersonalTestAccount(t, w.ctx, w.db, "Second Owner", "")
	execIdentity(t, w.ctx, w.db, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at) VALUES ($1,'email',$2,statement_timestamp())`, secondUserID, secondOwnerEmail)
	execIdentity(t, w.ctx, w.db, `INSERT INTO tenant_members (tenant_id,id,user_id) VALUES ($1,'owner-2',$2)`, tenant, secondUserID)
	execIdentity(t, w.ctx, w.db, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,'owner-2','owner')`, tenant)
	secondOwnerSubj, err := authz.NewMemberSubject(tenant, "owner-2")
	mustIdentity(t, err)

	// Last emergency owner cannot be demoted or deactivated while ssoRequired holds.
	_, err = w.svc.SetTenantMemberRole(w.ctx, w.owner, "demote-last-eo", w.owner.MemberID(), "admin", ownerOIDCSession.Token)
	requireIdentityError(t, err, http.StatusConflict, "emergency_owner_required")
	_, err = w.svc.SetTenantMemberActive(w.ctx, secondOwnerSubj, "deact-last-eo", w.owner.MemberID(), false)
	requireIdentityError(t, err, http.StatusConflict, "emergency_owner_required")

	// Adding a second emergency owner allows demoting one, automatically removing them from the list.
	execIdentity(t, w.ctx, w.db, `INSERT INTO account_passwords (user_id,password_hash,password_set_at)
		SELECT $1,password_hash,statement_timestamp() FROM account_passwords WHERE password_hash IS NOT NULL LIMIT 1`, secondUserID)
	curPolicy, err := w.svc.SignInPolicy(w.ctx, w.owner)
	mustIdentity(t, err)
	_, err = w.svc.UpdateSignInPolicy(w.ctx, w.owner, "p-two-eo", ownerOIDCSession.Token, identitybiz.SignInPolicyInput{
		PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168, SSORequired: true,
		EmergencyMemberIDs: []string{w.owner.MemberID(), "owner-2"}, ExpectedRevision: curPolicy.Revision,
	})
	mustIdentity(t, err)
	_, err = w.svc.SetTenantMemberRole(w.ctx, w.owner, "demote-second-eo", "owner-2", "admin", ownerOIDCSession.Token)
	mustIdentity(t, err)
	afterDemote, err := w.svc.SignInPolicy(w.ctx, w.owner)
	mustIdentity(t, err)
	if !slices.Equal(afterDemote.EmergencyMemberIDs, []string{w.owner.MemberID()}) {
		t.Fatalf("expected demoted owner removed from emergency list, got %v", afterDemote.EmergencyMemberIDs)
	}

	// Operator CLI method switches ssoRequired off and writes an audit event.
	mustIdentity(t, w.svc.OperatorDisableSSORequired(w.ctx, tenant))
	afterOp, err := w.svc.SignInPolicy(w.ctx, w.owner)
	mustIdentity(t, err)
	if afterOp.SSORequired {
		t.Fatal("expected OperatorDisableSSORequired to switch ssoRequired off")
	}
	var opAudits int
	mustIdentity(t, w.db.QueryRowContext(w.ctx, `SELECT count(*) FROM identity_audit_events WHERE tenant_id=$1 AND action='sso_required_disabled'`, tenant).Scan(&opAudits))
	if opAudits != 1 {
		t.Fatalf("expected 1 sso_required_disabled audit event, got %d", opAudits)
	}
}

func TestEmergencyAccessOnPostgres(t *testing.T) {
	w := newConnectionWorld(t)
	tenant := w.owner.TenantID()
	conn := w.active(w.owner, w.token)

	// Add a second active owner with a verified email who is NOT on the emergency list.
	secondEmail := "second-owner@example.test"
	otherOrg, err := w.svc.CreateTenant(w.ctx, identity.CreateTenantInput{
		Slug: "second-home", Name: "Second Home", OwnerName: "Second Owner", OwnerEmail: secondEmail,
	})
	mustIdentity(t, err)
	_, err = w.svc.CompleteAccountPasswordSetup(w.ctx, otherOrg.Setup.Token, connectionPassword)
	mustIdentity(t, err)
	var secondUserID string
	mustIdentity(t, w.db.QueryRowContext(w.ctx, `SELECT user_id::text FROM tenant_members WHERE (tenant_id,id)=($1,$2)`,
		otherOrg.TenantID, otherOrg.MemberID).Scan(&secondUserID))
	execIdentity(t, w.ctx, w.db, `INSERT INTO tenant_members (tenant_id,id,user_id) VALUES ($1,'owner-2',$2::uuid)`, tenant, secondUserID)
	execIdentity(t, w.ctx, w.db, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,'owner-2','owner')`, tenant)

	// Enable ssoRequired with only w.owner as emergency owner.
	linkStart, err := w.svc.StartIdentityLink(w.ctx, w.owner, conn.ID, connectionOrigin)
	mustIdentity(t, err)
	_, err = w.finish(tenant, conn.ID, linkStart, "owner-sub", nil)
	mustIdentity(t, err)
	ownerOIDC, err := w.signIn(tenant, conn.ID, "owner-sub", nil)
	mustIdentity(t, err)
	_, err = w.svc.UpdateSignInPolicy(w.ctx, w.owner, "p-on", ownerOIDC.Token, identitybiz.SignInPolicyInput{
		PasswordEnabled: false, JoinMode: identitybiz.JoinInviteOnly, SessionHours: 168,
		SSORequired: true, EmergencyMemberIDs: []string{w.owner.MemberID()},
	})
	mustIdentity(t, err)

	// Non-emergency owner is refused with 403 sso_required.
	secondAccount, _, err := w.svc.AccountPasswordLogin(w.ctx, "", identitybiz.PasswordLoginInput{Login: secondEmail, Password: connectionPassword})
	mustIdentity(t, err)
	attemptOther, err := w.svc.StartSignIn(w.ctx, tenant)
	mustIdentity(t, err)
	_, _, err = w.svc.IssueSignInTicket(w.ctx, secondAccount.Token, identitybiz.SignInTicketInput{State: attemptOther.State})
	requireIdentityError(t, err, http.StatusForbidden, "sso_required")

	// Emergency owner signs in to account center with password.
	ownerAccount, coMember, err := w.svc.AccountPasswordLogin(w.ctx, tenant, identitybiz.PasswordLoginInput{Login: "acme@example.test", Password: connectionPassword})
	mustIdentity(t, err)
	if coMember != nil {
		t.Fatal("account password login must not co-issue a member session when ssoRequired is true")
	}

	// Without code -> 403 emergency_code_required.
	attempt, err := w.svc.StartSignIn(w.ctx, tenant)
	mustIdentity(t, err)
	_, _, err = w.svc.IssueSignInTicket(w.ctx, ownerAccount.Token, identitybiz.SignInTicketInput{State: attempt.State})
	requireIdentityError(t, err, http.StatusForbidden, "emergency_code_required")

	// Request emergency verification code bound to ownerAccount.
	sender := &captureMailSender{}
	challenge, err := w.svc.RequestVerificationCode(w.ctx, ownerAccount.Token, identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeEmergency, Kind: "email", Target: "acme@example.test",
	})
	mustIdentity(t, err)
	mail := deliverVerificationCode(t, w.ctx, w.svc, sender)
	if mail.purpose != identitybiz.VerificationPurposeEmergency {
		t.Fatalf("unexpected verification purpose %q", mail.purpose)
	}

	// Wrong code -> 403 invalid_verification_code.
	_, _, err = w.svc.IssueSignInTicket(w.ctx, ownerAccount.Token, identitybiz.SignInTicketInput{
		State: attempt.State, ChallengeID: challenge.ChallengeID, Code: "000000", BrowserToken: challenge.BrowserToken,
	})
	requireIdentityError(t, err, http.StatusForbidden, "invalid_verification_code")

	// Old password sign-in (>15 minutes ago) -> 403 sso_required.
	execIdentity(t, w.ctx, w.db, `UPDATE account_sessions SET authenticated_at=statement_timestamp()-interval '16 minutes' WHERE revoked_at IS NULL`)
	_, _, err = w.svc.IssueSignInTicket(w.ctx, ownerAccount.Token, identitybiz.SignInTicketInput{
		State: attempt.State, ChallengeID: challenge.ChallengeID, Code: mail.code, BrowserToken: challenge.BrowserToken,
	})
	requireIdentityError(t, err, http.StatusForbidden, "sso_required")

	// Fresh password sign-in + right emergency code succeeds.
	execIdentity(t, w.ctx, w.db, `UPDATE account_sessions SET authenticated_at=statement_timestamp() WHERE revoked_at IS NULL`)
	ticket, _, err := w.svc.IssueSignInTicket(w.ctx, ownerAccount.Token, identitybiz.SignInTicketInput{
		State: attempt.State, ChallengeID: challenge.ChallengeID, Code: mail.code, BrowserToken: challenge.BrowserToken,
	})
	mustIdentity(t, err)
	emergencySession, err := w.svc.RedeemSignInTicket(w.ctx, tenant, attempt.State, ticket, attempt.BrowserToken, "req-emergency")
	mustIdentity(t, err)

	// Method is 'emergency', lasts at most 1 hour, and does not renew.
	if emergencySession.ExpiresAt.Sub(time.Now().UTC()) > time.Hour+time.Minute ||
		!emergencySession.RenewableUntil.Equal(emergencySession.ExpiresAt) {
		t.Fatalf("unexpected emergency session lifetime: %+v", emergencySession)
	}
	var method string
	mustIdentity(t, w.db.QueryRowContext(w.ctx, `SELECT method FROM member_sessions WHERE tenant_id=$1 AND method='emergency'`, tenant).Scan(&method))
	if method != "emergency" {
		t.Fatalf("unexpected session method %q", method)
	}
	execIdentity(t, w.ctx, w.db, `UPDATE member_sessions SET expires_at=statement_timestamp()+interval '20 minutes' WHERE tenant_id=$1 AND method='emergency'`, tenant)
	beforeRenew, err := w.svc.ResolveMemberSession(w.ctx, tenant, emergencySession.Token)
	mustIdentity(t, err)
	afterRenew, err := w.svc.RenewMemberSession(w.ctx, tenant, emergencySession.Token)
	mustIdentity(t, err)
	if !afterRenew.ExpiresAt.Equal(beforeRenew.ExpiresAt) {
		t.Fatalf("emergency session renewed: before=%v after=%v", beforeRenew.ExpiresAt, afterRenew.ExpiresAt)
	}

	// Audit event recorded and alert mails queued for all owners with verified email.
	var auditCount int
	mustIdentity(t, w.db.QueryRowContext(w.ctx, `SELECT count(*) FROM identity_audit_events
		WHERE tenant_id=$1 AND actor_member_id=$2 AND request_id='req-emergency' AND action='emergency_sign_in'`,
		tenant, w.owner.MemberID()).Scan(&auditCount))
	if auditCount != 1 {
		t.Fatalf("emergency_sign_in audit count = %d, want 1", auditCount)
	}
	for range 2 {
		worked, err := w.svc.DeliverNextIdentityMail(w.ctx, sender)
		mustIdentity(t, err)
		if !worked {
			t.Fatal("expected emergency alert mail for each owner")
		}
	}
	alerts := sender.drainEmergencies()
	if len(alerts) != 2 {
		t.Fatalf("expected 2 owner alert mails, got %+v", alerts)
	}
	gotTargets := []string{alerts[0].target, alerts[1].target}
	slices.Sort(gotTargets)
	if !slices.Equal(gotTargets, []string{"acme@example.test", secondEmail}) {
		t.Fatalf("unexpected alert recipients: %v", gotTargets)
	}
}
