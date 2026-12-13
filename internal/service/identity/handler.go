// Package identity implements the HTTP adapter for tenant members and credentials.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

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
	raw := func(method, path string, credentials authz.CredentialSet, handler kratoshttp.HandlerFunc) Route {
		return Route{
			Entry: routeauth.HTTPEntry{Method: method, Path: path, Credentials: credentials},
			Raw:   handler,
		}
	}
	gated := func(method, path string, credentials authz.CredentialSet, handler func(kratoshttp.Context, authz.Subject, string, string) error) Route {
		return Route{
			Entry: routeauth.HTTPEntry{Method: method, Path: path, Credentials: credentials},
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
	member := func(method, path string, handler func(kratoshttp.Context, authz.Subject, string) error) Route {
		return gated(method, path, authz.MemberCredentials, ignoreSessionToken(handler))
	}
	session := func(method, path string, handler func(kratoshttp.Context, authz.Subject, string) error) Route {
		return gated(method, path, authz.CredentialMemberSession, ignoreSessionToken(handler))
	}
	return []Route{
		raw(http.MethodGet, "/open/v1/account", authz.CredentialAnonymous, h.accountPage),
		raw(http.MethodGet, accountEnterPath, authz.CredentialAnonymous, h.accountEnter),
		raw(http.MethodPost, "/open/v1/account/session", authz.CredentialPassword, h.accountLogin),
		raw(http.MethodGet, "/open/v1/account/session", authz.CredentialAccountSession, h.accountSession),
		raw(http.MethodDelete, "/open/v1/account/session", authz.CredentialAccountSession, h.logoutAccountSession),
		raw(http.MethodGet, "/open/v1/account/organizations", authz.CredentialAccountSession, h.accountOrganizations),
		raw(http.MethodPut, "/open/v1/account/password", authz.CredentialAccountSession, h.changeAccountPassword),
		raw(http.MethodPost, "/open/v1/account/password-setup:inspect", authz.CredentialPasswordSetupToken, h.inspectAccountPasswordSetup),
		raw(http.MethodPost, "/open/v1/account/password-setup:complete", authz.CredentialPasswordSetupToken, h.completeAccountPasswordSetup),
		raw(http.MethodPost, "/open/v1/account/enter:issue", authz.CredentialAccountSession, h.issueSignInTicket),
		raw(http.MethodGet, organizationEnterPath, authz.CredentialAnonymous, h.startSignIn),
		raw(http.MethodPost, completeEnterPath, authz.CredentialSignInTicket, h.redeemSignInTicket),
		raw(http.MethodGet, "/open/v1/auth/methods", authz.CredentialAnonymous, h.signInMethods),
		raw(http.MethodGet, "/open/v1/auth/session", authz.CredentialMemberSession, h.memberSession),
		raw(http.MethodPost, "/open/v1/auth/session", authz.CredentialPassword, h.passwordLogin),
		raw(http.MethodPost, "/open/v1/auth/password-setup:inspect", authz.CredentialPasswordSetupToken, h.inspectPasswordSetup),
		raw(http.MethodPost, "/open/v1/auth/password-setup:complete", authz.CredentialPasswordSetupToken, h.completePasswordSetup),
		gated(http.MethodPut, "/open/v1/me/password", authz.CredentialMemberSession, h.changePassword),
		raw(http.MethodDelete, "/open/v1/auth/session", authz.CredentialAnonymous|authz.CredentialMemberSession, h.logoutMemberSession),
		member(http.MethodGet, "/open/v1/tenant", h.tenantProfile),
		member(http.MethodGet, "/open/v1/tenant/members", h.tenantMembers),
		member(http.MethodPost, "/open/v1/tenant/members", h.createTenantMember),
		member(http.MethodGet, "/open/v1/tenant/members/{memberId}", h.tenantMember),
		member(http.MethodPut, "/open/v1/tenant/members/{memberId}/profile", h.updateTenantMemberProfile),
		member(http.MethodPut, "/open/v1/tenant/members/{memberId}/active", h.setTenantMemberActive),
		gated(http.MethodPut, "/open/v1/tenant/members/{memberId}/role", authz.CredentialMemberSession, h.setTenantMemberRole),
		member(http.MethodPut, "/open/v1/tenant/members/{memberId}/login", h.setTenantMemberLogin),
		session(http.MethodPost, "/open/v1/tenant/members/{memberId}/password-setup", h.issuePasswordSetup),
		member(http.MethodGet, "/open/v1/tenant/members/{memberId}/access-tokens", h.memberAccessTokens),
		session(http.MethodPost, "/open/v1/tenant/members/{memberId}/access-tokens", h.issueMemberAccessToken),
		member(http.MethodDelete, "/open/v1/tenant/members/{memberId}/access-tokens/{tokenId}", h.revokeMemberAccessToken),
		member(http.MethodGet, "/open/v1/tenant/organization-directory", h.organizationDirectory),
		member(http.MethodPut, "/open/v1/tenant/organization-directory", h.replaceOrganizationDirectory),
		member(http.MethodGet, "/open/v1/tenant/permission-groups", h.tenantPermissionGroups),
		member(http.MethodPost, "/open/v1/tenant/permission-groups", h.createTenantPermissionGroup),
		member(http.MethodGet, "/open/v1/tenant/permission-groups/{groupId}", h.tenantPermissionGroup),
		member(http.MethodPut, "/open/v1/tenant/permission-groups/{groupId}", h.updateTenantPermissionGroup),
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
