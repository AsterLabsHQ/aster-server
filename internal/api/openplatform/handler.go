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

	domain "ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/webhook"
)

// Service is the OpenPlatform operations required by the HTTP adapter.
type Service interface {
	Applications(context.Context, authz.Subject) ([]domain.Application, error)
	CreateApplication(context.Context, authz.Subject, string, domain.CreateApplicationInput) (domain.Application, error)
	ApplicationInstallations(context.Context, authz.Subject) ([]domain.ApplicationInstallation, error)
	InstallApplication(context.Context, authz.Subject, string, domain.InstallApplicationInput) (domain.ApplicationInstallationCredential, error)
	RotateApplicationSecret(context.Context, authz.Subject, string, string) (domain.ApplicationInstallationCredential, error)
	UninstallApplication(context.Context, authz.Subject, string, string) error
	ApplicationProjectGrants(context.Context, authz.Subject, string) ([]domain.ApplicationProjectGrant, error)
	SetApplicationProjectGrant(context.Context, authz.Subject, string, string, string, string) (domain.ApplicationProjectGrant, error)
	RemoveApplicationProjectGrant(context.Context, authz.Subject, string, string, string) error
	ApplicationIdentity(context.Context, authz.InstallationBearer) (domain.ApplicationIdentity, error)
	IssueApplicationToken(context.Context, string, string, string, []string) (domain.ApplicationAccessToken, error)
	ResolveApplicationToken(context.Context, string) (authz.InstallationBearer, error)
	EventSubscriptions(context.Context, domain.EventActor, string) ([]domain.EventSubscription, error)
	CreateEventSubscription(context.Context, domain.EventActor, domain.CreateEventSubscriptionInput) (domain.EventSubscription, error)
	DeleteEventSubscription(context.Context, domain.EventActor, string) error
	EventSubscriptionEvents(context.Context, domain.EventActor, string, domain.EventFeedQuery) (domain.EventFeedPage, error)
	EventSubscriptionCheckpoint(context.Context, domain.EventActor, string) (domain.EventCheckpoint, error)
	PrepareWebhookVerification(context.Context, domain.EventActor, string) (domain.WebhookVerification, error)
	ActivateVerifiedWebhook(context.Context, domain.EventActor, domain.WebhookVerification) (domain.EventSubscription, error)
	WebhookDeliveries(context.Context, domain.EventActor, string, domain.WebhookDeliveryQuery) (domain.WebhookDeliveryPage, error)
	ReplayWebhookDelivery(context.Context, domain.EventActor, string, string) (domain.WebhookDelivery, error)
}

// Hooks connect the adapter to request validation and access reporting at the
// HTTP composition root.
type Hooks struct {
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
	service       Service
	hooks         Hooks
	signingKey    []byte
	webhookClient *webhook.Client
}

func NewHandler(service Service, signingKey []byte, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks, signingKey: slices.Clone(signingKey), webhookClient: webhook.NewClient()}
}

// Route describes the authorized HTTP entry used by both routing and catalog generation.
type Route struct {
	Entry   authz.HTTPEntry
	Handler func(kratoshttp.Context, domain.EventActor, string) error
}

// TokenRoute declares the raw installation-secret exchange separately from
// bearer-authorized routes.
func (h *Handler) TokenRoute() (authz.HTTPEntry, kratoshttp.HandlerFunc) {
	return authz.HTTPEntry{Method: http.MethodPost, Path: "/oauth/token", Credentials: authz.CredentialInstallationSecret}, h.applicationToken
}

func (h *Handler) Routes() []Route {
	member := func(method, path string, handler func(kratoshttp.Context, domain.EventActor, string) error) Route {
		return Route{
			Entry:   authz.HTTPEntry{Method: method, Path: path, Credentials: authz.MemberCredentials},
			Handler: h.requireService(handler),
		}
	}
	event := func(method, path string, handler func(kratoshttp.Context, domain.EventActor, string) error, scope string) Route {
		entry := authz.HTTPEntry{Method: method, Path: path, Credentials: authz.MemberOrInstallationCredentials}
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
		member(http.MethodGet, "/open/v1/applications", h.applications),
		member(http.MethodPost, "/open/v1/applications", h.createApplication),
		member(http.MethodGet, "/open/v1/application-installations", h.applicationInstallations),
		member(http.MethodPost, "/open/v1/application-installations", h.installApplication),
		member(http.MethodPost, "/open/v1/application-installations/{installationId}:rotate-secret", h.rotateApplicationSecret),
		member(http.MethodDelete, "/open/v1/application-installations/{installationId}", h.uninstallApplication),
		member(http.MethodGet, "/open/v1/application-installations/{installationId}/projects", h.applicationProjectGrants),
		member(http.MethodPut, "/open/v1/application-installations/{installationId}/projects/{projectId}", h.setApplicationProjectGrant),
		member(http.MethodDelete, "/open/v1/application-installations/{installationId}/projects/{projectId}", h.removeApplicationProjectGrant),
		event(http.MethodGet, "/open/v1/event-types", h.eventCatalog, ""),
		event(http.MethodGet, "/open/v1/subscriptions", h.eventSubscriptions, domain.ApplicationScopeEventsManage),
		event(http.MethodPost, "/open/v1/subscriptions", h.createEventSubscription, domain.ApplicationScopeEventsManage),
		event(http.MethodDelete, "/open/v1/subscriptions/{subscriptionId}", h.deleteEventSubscription, domain.ApplicationScopeEventsManage),
		event(http.MethodGet, "/open/v1/subscriptions/{subscriptionId}/events", h.subscriptionEvents, domain.ApplicationScopeEventsRead),
		event(http.MethodGet, "/open/v1/subscriptions/{subscriptionId}/checkpoint", h.subscriptionCheckpoint, domain.ApplicationScopeEventsRead),
		event(http.MethodPost, "/open/v1/subscriptions/{subscriptionId}:verify", h.verifySubscription, domain.ApplicationScopeEventsManage),
		event(http.MethodGet, "/open/v1/subscriptions/{subscriptionId}/deliveries", h.subscriptionDeliveries, domain.ApplicationScopeEventsManage),
		event(http.MethodPost, "/open/v1/subscriptions/{subscriptionId}/deliveries/{deliveryId}:redeliver", h.replaySubscriptionDelivery, domain.ApplicationScopeEventsManage),
	}
}

func (h *Handler) requireService(handler func(kratoshttp.Context, domain.EventActor, string) error) func(kratoshttp.Context, domain.EventActor, string) error {
	return func(ctx kratoshttp.Context, actor domain.EventActor, requestID string) error {
		if h.service == nil {
			return h.handleError(ctx, requestID, errors.New("openplatform service not configured"))
		}
		return handler(ctx, actor, requestID)
	}
}

func (h *Handler) handleError(ctx kratoshttp.Context, requestID string, err error) error {
	mapped := errs.MapHTTP(err)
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
	return ctx.JSON(status, errs.ResponseBody{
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
