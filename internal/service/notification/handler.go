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
		h.memberRoute(routeauth.ListMemberNotificationsMethod, routeauth.ListMemberNotificationsPath, h.memberNotifications),
		h.memberRoute(routeauth.CountUnreadMemberNotificationsMethod, routeauth.CountUnreadMemberNotificationsPath, h.countUnreadMemberNotifications),
	}
}

func (h *Handler) InboxDetailRoutes() []Route {
	return []Route{
		h.memberRoute(routeauth.MarkMemberNotificationReadMethod, routeauth.MarkMemberNotificationReadPath, h.markMemberNotificationRead),
		h.memberRoute(routeauth.GetMemberMetricDigestMethod, routeauth.GetMemberMetricDigestPath, h.memberMetricDigest),
		h.memberRoute(routeauth.MarkMemberNotificationsReadMethod, routeauth.MarkMemberNotificationsReadPath, h.markMemberNotificationsRead),
	}
}

func (h *Handler) SpaceChannelRoutes() []Route {
	return []Route{
		h.memberRoute(routeauth.ListSpaceNotificationChannelsMethod, routeauth.ListSpaceNotificationChannelsPath, h.listSpaceNotificationChannels),
		h.memberRoute(routeauth.CreateSpaceNotificationChannelMethod, routeauth.CreateSpaceNotificationChannelPath, h.createSpaceNotificationChannel),
		h.memberRoute(routeauth.GetSpaceNotificationChannelMethod, routeauth.GetSpaceNotificationChannelPath, h.getSpaceNotificationChannel),
		h.memberRoute(routeauth.UpdateSpaceNotificationChannelMethod, routeauth.UpdateSpaceNotificationChannelPath, h.updateSpaceNotificationChannel),
		h.memberRoute(routeauth.DeleteSpaceNotificationChannelMethod, routeauth.DeleteSpaceNotificationChannelPath, h.deleteSpaceNotificationChannel),
	}
}

func (h *Handler) ProjectChannelRoute() Route {
	return h.memberRoute(routeauth.ListProjectNotificationChannelsMethod, routeauth.ListProjectNotificationChannelsPath, h.listProjectNotificationChannels)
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
