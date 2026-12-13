// Package notification serves the member inbox and notification channel HTTP routes.
package notification

import (
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// Hooks reuse the transport-wide validation and error response policy.
type Hooks struct {
	ReadJSON                 func(kratoshttp.Context, any, func([]byte) error) bool
	ReadPage                 func(kratoshttp.Context, url.Values, int) (limit int, cursor string, ok bool)
	ValidateObjectProperties func([]byte, ...string) error
	ValidIdentifier          func(string) bool
	RequestHasBody           func(*http.Request) bool
	WriteError               func(kratoshttp.Context, int, string, string) error
	HandleError              func(kratoshttp.Context, string, error) error
}

type Handler struct {
	service notificationbiz.Repo
	hooks   Hooks
}

func NewHandler(service notificationbiz.Repo, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}

type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(kratoshttp.Context, authz.Subject, string) error
}

func (h *Handler) memberRoute(method, path string, handler func(kratoshttp.Context, authz.Subject, string) error) Route {
	return Route{
		Entry: routeauth.HTTPEntry{Method: method, Path: path, Credentials: authz.MemberCredentials},
		Handler: func(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
			if h.service == nil {
				return h.hooks.HandleError(ctx, requestID, errors.New("notification service not configured"))
			}
			return handler(ctx, subject, requestID)
		},
	}
}

func (h *Handler) InboxOverviewRoutes() []Route {
	return []Route{
		h.memberRoute(http.MethodGet, "/open/v1/me/notifications", h.memberNotifications),
		h.memberRoute(http.MethodGet, "/open/v1/me/notifications/unread-count", h.countUnreadMemberNotifications),
	}
}

func (h *Handler) InboxDetailRoutes() []Route {
	return []Route{
		h.memberRoute(http.MethodPost, "/open/v1/me/notifications/{notificationId}:read", h.markMemberNotificationRead),
		h.memberRoute(http.MethodGet, "/open/v1/me/notifications/{notificationId}/metric-digest", h.memberMetricDigest),
		h.memberRoute(http.MethodPost, "/open/v1/me/notifications:mark-all-read", h.markMemberNotificationsRead),
	}
}

func (h *Handler) SpaceChannelRoutes() []Route {
	return []Route{
		h.memberRoute(http.MethodGet, "/open/v1/spaces/{spaceId}/notification-channels", h.listSpaceNotificationChannels),
		h.memberRoute(http.MethodPost, "/open/v1/spaces/{spaceId}/notification-channels", h.createSpaceNotificationChannel),
		h.memberRoute(http.MethodGet, "/open/v1/spaces/{spaceId}/notification-channels/{channelId}", h.getSpaceNotificationChannel),
		h.memberRoute(http.MethodPatch, "/open/v1/spaces/{spaceId}/notification-channels/{channelId}", h.updateSpaceNotificationChannel),
		h.memberRoute(http.MethodDelete, "/open/v1/spaces/{spaceId}/notification-channels/{channelId}", h.deleteSpaceNotificationChannel),
	}
}

func (h *Handler) ProjectChannelRoute() Route {
	return h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/notification-channels", h.listProjectNotificationChannels)
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context, validate func([]byte) error) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, &input, validate) {
		var zero T
		return zero, false
	}
	return input, true
}

type itemList[T any] struct {
	Items []T `json:"items"`
}
