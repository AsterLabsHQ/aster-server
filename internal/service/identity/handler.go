// Package identity implements the HTTP adapter for tenant members and credentials.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitypb "github.com/AsterLabsHQ/aster-proto/business/identity/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// Hooks connect the adapter to request validation and access reporting.
type Hooks struct {
	ResolveSite             func(context.Context, *http.Request) (Site, error)
	OrganizationOrigin      func(string) (string, error)
	AccountOrigin           string
	ReadJSON                func(kratoshttp.Context, int64, func([]byte) error, any) bool
	ReadPage                func(kratoshttp.Context, url.Values, int) (limit int, cursor string, ok bool)
	JSONBodyLimit           int64
	ValidateObject          func([]byte) error
	ValidateObjectMembers   func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ReadPermissionGroupJSON func(kratoshttp.Context, any) bool
	ValidIdentifier         func(string) bool
	LimitRequestBody        func(kratoshttp.Context, int64) io.ReadCloser
	RequestID               func(kratoshttp.Context) (string, error)
	WriteError              func(kratoshttp.Context, int, string, string) error
	WriteOAuthError         func(kratoshttp.Context, int, string, string) error
	ReportError             func(kratoshttp.Context, string, error) error
	ObserveErrorCode        func(context.Context, string)
	ObserveMember           func(context.Context, string, string)
	LogFailure              func(context.Context, string, string, error)
}

type HandlerOption func(*Handler)

// WithRateLimitConfig overrides the default in-process rate limits on public auth endpoints.
func WithRateLimitConfig(cfg RateLimitConfig) HandlerOption {
	return func(h *Handler) {
		h.rateLimiter = newAuthRateLimiter(cfg)
	}
}

// WithTrustedAuthProxyCIDRs enables forwarded addresses only for the given peers.
func WithTrustedAuthProxyCIDRs(prefixes []netip.Prefix) HandlerOption {
	return func(h *Handler) {
		h.trustedAuthProxyCIDRs = slices.Clone(prefixes)
	}
}

type Handler struct {
	trustedAuthProxyCIDRs []netip.Prefix
	service               identitybiz.Repo
	secureCookies         bool
	hooks                 Hooks
	rateLimiter           *authRateLimiter
}

func NewHandler(service identitybiz.Repo, secureCookies bool, hooks Hooks, opts ...HandlerOption) *Handler {
	h := &Handler{
		service:       service,
		secureCookies: secureCookies,
		hooks:         hooks,
		rateLimiter:   newAuthRateLimiter(defaultRateLimitConfig()),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// Route pairs the HTTP contract entry with its raw or authorized handler.
type Route struct {
	Entry      routeauth.HTTPEntry
	Raw        kratoshttp.HandlerFunc
	Authorized func(ctx kratoshttp.Context, subject authz.Subject, requestID, sessionToken string) error
}

var (
	ErrUnauthenticated = errs.Unauthorized("unauthenticated", "invalid or missing authentication credential")
	errNotConfigured   = errors.New("identity service not configured")
)

func (h *Handler) Routes() []Route {
	raw := func(binding routeauth.Binding, credentials authz.CredentialSet, handler kratoshttp.HandlerFunc) Route {
		return Route{
			Entry: routeauth.HTTPEntry{Binding: binding, Credentials: credentials},
			Raw:   handler,
		}
	}
	gated := func(binding routeauth.Binding, credentials authz.CredentialSet, handler func(kratoshttp.Context, authz.Subject, string, string) error) Route {
		return Route{
			Entry: routeauth.HTTPEntry{Binding: binding, Credentials: credentials},
			Authorized: func(ctx kratoshttp.Context, subject authz.Subject, requestID, sessionToken string) error {
				if h.service == nil {
					return h.hooks.ReportError(ctx, requestID, errNotConfigured)
				}
				return handler(ctx, subject, requestID, sessionToken)
			},
		}
	}
	ignoreSessionToken := func(handler func(kratoshttp.Context, authz.Subject, string) error) func(kratoshttp.Context, authz.Subject, string, string) error {
		return func(ctx kratoshttp.Context, subject authz.Subject, requestID, _ string) error {
			return handler(ctx, subject, requestID)
		}
	}
	member := func(binding routeauth.Binding, handler func(kratoshttp.Context, authz.Subject, string) error) Route {
		return gated(binding, authz.MemberCredentials, ignoreSessionToken(handler))
	}
	session := func(binding routeauth.Binding, handler func(kratoshttp.Context, authz.Subject, string) error) Route {
		return gated(binding, authz.CredentialMemberSession, ignoreSessionToken(handler))
	}
	return []Route{
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIGetAccountCenter), authz.CredentialAnonymous, h.accountPage),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIGetAccountEnter), authz.CredentialAnonymous, h.accountEnter),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIGetAccountSignInOptions), authz.CredentialAnonymous, h.accountSignInOptions),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPICreateAccountSession), authz.CredentialPassword, h.accountLogin),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIGetAccountSession), authz.CredentialAccountSession, h.accountSession),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIRenewAccountSession), authz.CredentialAccountSession, h.renewAccountSession),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIDeleteAccountSession), authz.CredentialAccountSession, h.logoutAccountSession),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIListAccountOrganizations), authz.CredentialAccountSession, h.accountOrganizations),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPICreateAccountOrganization), authz.CredentialAccountSession, h.createAccountOrganization),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIChangeAccountPassword), authz.CredentialAccountSession, h.changeAccountPassword),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIInspectAccountPasswordSetup), authz.CredentialPasswordSetupToken, h.inspectAccountPasswordSetup),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPICompleteAccountPasswordSetup), authz.CredentialPasswordSetupToken, h.completeAccountPasswordSetup),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIRequestVerificationCode), authz.CredentialAnonymous|authz.CredentialAccountSession, h.requestVerificationCode),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPICreateAccountSessionByCode), authz.CredentialVerificationCode, h.accountLoginByCode),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIRegisterAccount), authz.CredentialVerificationCode, h.registerAccount),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIResetAccountPassword), authz.CredentialVerificationCode, h.resetAccountPassword),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIListAccountContacts), authz.CredentialAccountSession, h.accountContacts),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIAddAccountContact), authz.CredentialAccountSession, h.addAccountContact),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIDeleteAccountContact), authz.CredentialAccountSession, h.deleteAccountContact),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIInspectAccountInvitation), authz.CredentialAnonymous, h.inspectAccountInvitation),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIListAccountInvitations), authz.CredentialAccountSession, h.accountInvitations),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIAcceptAccountInvitation), authz.CredentialAccountSession, h.acceptAccountInvitation),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIDeclineAccountInvitation), authz.CredentialAccountSession, h.declineAccountInvitation),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIGetPlatformSettings), authz.CredentialAccountSession, h.platformSettings),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIUpdatePlatformSettings), authz.CredentialAccountSession, h.updatePlatformSettings),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIIssueOrganizationSignInTicket), authz.CredentialAccountSession, h.issueSignInTicket),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIStartOrganizationSignIn), authz.CredentialAnonymous, h.startSignIn),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPICompleteOrganizationSignIn), authz.CredentialSignInTicket, h.redeemSignInTicket),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIGetSignInMethods), authz.CredentialAnonymous, h.signInMethods),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIStartConnectionSignIn), authz.CredentialAnonymous, h.startConnectionSignIn),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPICompleteConnectionSignIn), authz.CredentialAnonymous, h.completeConnectionSignIn),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIGetMemberSession), authz.CredentialMemberSession, h.memberSession),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIRenewMemberSession), authz.CredentialMemberSession, h.renewMemberSession),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPICreatePasswordSession), authz.CredentialPassword, h.passwordLogin),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPIInspectPasswordSetup), authz.CredentialPasswordSetupToken, h.inspectPasswordSetup),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPICompletePasswordSetup), authz.CredentialPasswordSetupToken, h.completePasswordSetup),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIChangeOwnPassword), authz.CredentialMemberSession, h.changePassword),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIListOwnSessions), authz.CredentialMemberSession, h.activeMemberSessions),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIEndOwnSession), authz.CredentialMemberSession, h.endMemberSession),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIEndOtherOwnSessions), authz.CredentialMemberSession, h.endOtherMemberSessions),
		session(routeauth.HTTP(identitypb.OperationSessionsAPIListOwnIdentityLinks), h.identityLinks),
		session(routeauth.HTTP(identitypb.OperationSessionsAPIStartOwnIdentityLink), h.startIdentityLink),
		session(routeauth.HTTP(identitypb.OperationSessionsAPIRemoveOwnIdentityLink), h.removeIdentityLink),
		session(routeauth.HTTP(identitypb.OperationSessionsAPIListIdentityConnections), h.identityConnections),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPICreateIdentityConnection), authz.CredentialMemberSession, h.createIdentityConnection),
		session(routeauth.HTTP(identitypb.OperationSessionsAPIGetIdentityConnection), h.identityConnection),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIUpdateIdentityConnection), authz.CredentialMemberSession, h.updateIdentityConnection),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIDeleteIdentityConnection), authz.CredentialMemberSession, h.deleteIdentityConnection),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPITestIdentityConnection), authz.CredentialMemberSession, h.testIdentityConnection),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIActivateIdentityConnection), authz.CredentialMemberSession, h.setIdentityConnectionActive(true)),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIDisableIdentityConnection), authz.CredentialMemberSession, h.setIdentityConnectionActive(false)),
		session(routeauth.HTTP(identitypb.OperationSessionsAPIGetSignInPolicy), h.signInPolicy),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIUpdateSignInPolicy), authz.CredentialMemberSession, h.updateSignInPolicy),
		session(routeauth.HTTP(identitypb.OperationSessionsAPIListTenantDomains), h.tenantDomains),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPICreateTenantDomain), authz.CredentialMemberSession, h.createTenantDomain),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIVerifyTenantDomain), authz.CredentialMemberSession, h.verifyTenantDomain),
		gated(routeauth.HTTP(identitypb.OperationSessionsAPIDeleteTenantDomain), authz.CredentialMemberSession, h.deleteTenantDomain),
		raw(routeauth.HTTP(identitypb.OperationSessionsAPILogoutMemberSession), authz.CredentialAnonymous|authz.CredentialMemberSession, h.logoutMemberSession),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIGetCurrentTenantProfile), h.tenantProfile),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIListTenantMembers), h.tenantMembers),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPICreateTenantMember), h.createTenantMember),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIGetTenantMember), h.tenantMember),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIUpdateTenantMemberProfile), h.updateTenantMemberProfile),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPISetTenantMemberActive), h.setTenantMemberActive),
		gated(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPISetTenantMemberRole), authz.CredentialMemberSession, h.setTenantMemberRole),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPISetTenantMemberLogin), h.setTenantMemberLogin),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIListTenantInvitations), h.tenantInvitations),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPICreateTenantInvitations), h.createTenantInvitations),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIResendTenantInvitation), h.resendTenantInvitation),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIRevokeTenantInvitation), h.revokeTenantInvitation),
		session(routeauth.HTTP(identitypb.OperationSessionsAPIIssuePasswordSetup), h.issuePasswordSetup),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIListMemberAccessTokens), h.memberAccessTokens),
		session(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIIssueMemberAccessToken), h.issueMemberAccessToken),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIRevokeMemberAccessToken), h.revokeMemberAccessToken),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIGetOrganizationDirectory), h.organizationDirectory),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIReplaceOrganizationDirectory), h.replaceOrganizationDirectory),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIListTenantPermissionGroups), h.tenantPermissionGroups),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPICreateTenantPermissionGroup), h.createTenantPermissionGroup),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIGetTenantPermissionGroup), h.tenantPermissionGroup),
		member(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIUpdateTenantPermissionGroup), h.updateTenantPermissionGroup),
	}
}

func (h *Handler) Me(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if h.service == nil {
		return h.hooks.ReportError(ctx, requestID, errNotConfigured)
	}
	member, err := h.service.Me(ctx, subject)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context) (T, bool) {
	return readJSONWithValidator[T](h, ctx, h.hooks.JSONBodyLimit, h.hooks.ValidateObject)
}

func readJSONWithValidator[T any](h *Handler, ctx kratoshttp.Context, limit int64, validator func([]byte) error) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, limit, validator, &input) {
		var zero T
		return zero, false
	}
	return input, true
}

type itemList[T any] struct {
	Items []T `json:"items"`
}

func listItems[T any](ctx kratoshttp.Context, items []T) error {
	if items == nil {
		items = []T{}
	}
	return ctx.JSON(http.StatusOK, itemList[T]{Items: items})
}
