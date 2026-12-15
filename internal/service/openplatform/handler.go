// Package openplatform implements the HTTP adapter for application management,
// token exchange, customer event subscriptions, and webhook deliveries.
package openplatform

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitypb "github.com/AsterLabsHQ/aster-proto/business/identity/v1"
	sharedidentitypb "github.com/AsterLabsHQ/aster-proto/common/identity/v1"
	oauthpb "github.com/AsterLabsHQ/aster-proto/openapi/oauth/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

type Hooks struct {
	WebhookVerifier     openplatformbiz.WebhookVerifier
	Organization        func(context.Context, *http.Request) (string, error)
	ReadJSON            func(kratoshttp.Context, any) bool
	ValidIdentifier     func(string) bool
	LimitRequestBody    func(kratoshttp.Context, int64) io.ReadCloser
	RequestID           func(kratoshttp.Context) (string, error)
	WriteOAuthError     func(kratoshttp.Context, int, string, string) error
	ObserveErrorCode    func(context.Context, string)
	ObserveInstallation func(context.Context, string)
	LogFailure          func(context.Context, string, string, error)
}

type Handler struct {
	service    openplatformbiz.Repo
	hooks      Hooks
	signingKey []byte
}

func NewHandler(service openplatformbiz.Repo, signingKey []byte, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks, signingKey: slices.Clone(signingKey)}
}

// Route describes the authorized HTTP entry used by both routing and catalog generation.
type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(kratoshttp.Context, openplatformbiz.EventActor, string) error
}

// TokenRoute declares the raw installation-secret exchange separately from
// bearer-authorized routes.
func (h *Handler) TokenRoute() (routeauth.HTTPEntry, kratoshttp.HandlerFunc) {
	return routeauth.HTTPEntry{Binding: routeauth.HTTP(oauthpb.OperationOAuthApplicationsAPIIssueApplicationAccessToken), Credentials: authz.CredentialInstallationSecret}, h.applicationToken
}

func (h *Handler) Routes() []Route {
	member := func(binding routeauth.Binding, handler func(kratoshttp.Context, openplatformbiz.EventActor, string) error) Route {
		return Route{
			Entry:   routeauth.HTTPEntry{Binding: binding, Credentials: authz.MemberCredentials},
			Handler: h.requireService(handler),
		}
	}
	event := func(binding routeauth.Binding, handler func(kratoshttp.Context, openplatformbiz.EventActor, string) error, scope string) Route {
		entry := routeauth.HTTPEntry{Binding: binding, Credentials: authz.MemberOrInstallationCredentials}
		if scope == "" {
			// Match the catalog's single route alternative with no required scopes.
			entry.ApplicationScopes = [][]string{nil}
		} else {
			entry.ApplicationScopes = [][]string{{scope}}
			handler = h.requireService(handler)
		}
		return Route{Entry: entry, Handler: handler}
	}
	return []Route{
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPIListApplications), h.applications),
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPICreateApplication), h.createApplication),
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPIListApplicationInstallations), h.applicationInstallations),
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPIInstallApplication), h.installApplication),
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPIRotateApplicationSecret), h.rotateApplicationSecret),
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPIUninstallApplication), h.uninstallApplication),
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPIListApplicationProjectGrants), h.applicationProjectGrants),
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPISetApplicationProjectGrant), h.setApplicationProjectGrant),
		member(routeauth.HTTP(identitypb.OperationBusinessApplicationsAPIRemoveApplicationProjectGrant), h.removeApplicationProjectGrant),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPIListEventTypes), h.eventCatalog, ""),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPIListEventSubscriptions), h.eventSubscriptions, openplatformbiz.ApplicationScopeEventsManage),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPICreateEventSubscription), h.createEventSubscription, openplatformbiz.ApplicationScopeEventsManage),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPIDeleteEventSubscription), h.deleteEventSubscription, openplatformbiz.ApplicationScopeEventsManage),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPIListSubscriptionEvents), h.subscriptionEvents, openplatformbiz.ApplicationScopeEventsRead),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPIGetSubscriptionCheckpoint), h.subscriptionCheckpoint, openplatformbiz.ApplicationScopeEventsRead),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPIVerifyWebhookSubscription), h.verifySubscription, openplatformbiz.ApplicationScopeEventsManage),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPIListSubscriptionDeliveries), h.subscriptionDeliveries, openplatformbiz.ApplicationScopeEventsManage),
		event(routeauth.HTTP(sharedidentitypb.OperationApplicationsAPIReplayWebhookDelivery), h.replaySubscriptionDelivery, openplatformbiz.ApplicationScopeEventsManage),
	}
}

func (h *Handler) requireService(handler func(kratoshttp.Context, openplatformbiz.EventActor, string) error) func(kratoshttp.Context, openplatformbiz.EventActor, string) error {
	return func(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
		if h.service == nil {
			return h.handleError(ctx, requestID, errors.New("openplatform service not configured"))
		}
		return handler(ctx, actor, requestID)
	}
}

func (h *Handler) handleError(ctx kratoshttp.Context, requestID string, err error) error {
	mapped := httperr.MapHTTP(err)
	if mapped.WWWAuthenticate != "" {
		ctx.Response().Header().Set("WWW-Authenticate", mapped.WWWAuthenticate)
	}
	if mapped.Internal {
		h.hooks.LogFailure(ctx, "API request failed", requestID, err)
	}
	return h.writeErrorWithDetails(ctx, mapped.Status, mapped.Code, mapped.Message, mapped.Details)
}

func (h *Handler) writeError(ctx kratoshttp.Context, status int, code, message string) error {
	return h.writeErrorWithDetails(ctx, status, code, message, nil)
}

func (h *Handler) writeErrorWithDetails(ctx kratoshttp.Context, status int, code, message string, details any) error {
	h.hooks.ObserveErrorCode(ctx, code)
	return ctx.JSON(status, httperr.ResponseBody{
		Code: code, Message: message, Details: details, RequestID: ctx.Response().Header().Get("X-Request-ID"),
	})
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, &input) {
		var zero T
		return zero, false
	}
	return input, true
}

type itemList[T any] struct {
	Items []T `json:"items"`
}
