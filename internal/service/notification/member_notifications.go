package notification

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) memberNotifications(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	query, ok := h.readMemberNotificationQuery(ctx)
	if !ok {
		return nil
	}
	page, err := h.service.MemberNotifications(ctx, subject, query)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	if page.Items == nil {
		page.Items = []notificationbiz.MemberNotification{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) memberMetricDigest(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "metric digest reads do not accept query parameters")
	}
	content, err := h.service.MemberMetricDigest(ctx, subject, ctx.Vars().Get("notificationId"))
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, content)
}

func (h *Handler) readMemberNotificationQuery(ctx kratoshttp.Context) (notificationbiz.MemberNotificationQuery, bool) {
	var query notificationbiz.MemberNotificationQuery
	values, ok := h.readMemberNotificationFilters(ctx, "projectId", "kind", "limit", "cursor", "unreadOnly")
	if !ok {
		return query, false
	}
	limit, cursor, ok := h.hooks.ReadPage(ctx, values, 512)
	if !ok {
		return query, false
	}
	if values.Has("cursor") && cursor == "" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous inbox page")
		return query, false
	}
	unreadOnly := values.Get("unreadOnly")
	if values.Has("unreadOnly") && unreadOnly != "true" && unreadOnly != "false" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unreadOnly must be true or false")
		return query, false
	}
	return notificationbiz.MemberNotificationQuery{
		ProjectID: values.Get("projectId"), Kind: values.Get("kind"), UnreadOnly: unreadOnly == "true",
		Limit: limit, Cursor: cursor,
	}, true
}

func (h *Handler) readMemberNotificationFilters(ctx kratoshttp.Context, allowed ...string) (url.Values, bool) {
	values, err := routeauth.Query(ctx)
	if err != nil {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid inbox query parameters")
		return nil, false
	}
	for key, entries := range values {
		if len(entries) != 1 || !slices.Contains(allowed, key) {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated inbox query parameter")
			return nil, false
		}
	}
	if values.Has("projectId") && !h.hooks.ValidIdentifier(values.Get("projectId")) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply a valid project identifier")
		return nil, false
	}
	if values.Has("kind") && !notificationbiz.ValidMemberNotificationKind(values.Get("kind")) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply a supported notification kind")
		return nil, false
	}
	return values, true
}

func (h *Handler) countUnreadMemberNotifications(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	values, ok := h.readMemberNotificationFilters(ctx, "projectId", "kind")
	if !ok {
		return nil
	}
	count, err := h.service.CountUnreadMemberNotifications(ctx, subject, values.Get("projectId"), values.Get("kind"))
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		UnreadCount int64 `json:"unreadCount"`
	}{UnreadCount: count})
}

func (h *Handler) markMemberNotificationRead(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "marking this notification read takes no query parameters")
	}
	var input struct {
		MergeCount int `json:"mergeCount"`
	}
	if !h.hooks.ReadJSON(ctx, &input, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "mergeCount")
	}) {
		return nil
	}
	notification, err := h.service.MarkMemberNotificationRead(ctx, subject, ctx.Vars().Get("notificationId"), input.MergeCount)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, notification)
}

func (h *Handler) markMemberNotificationsRead(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	values, ok := h.readMemberNotificationFilters(ctx, "projectId")
	if !ok {
		return nil
	}
	input, ok := readJSON[itemList[notificationbiz.MemberNotificationReadSnapshot]](h, ctx, h.validateMemberNotificationSnapshots)
	if !ok {
		return nil
	}
	marked, err := h.service.MarkMemberNotificationsRead(ctx, subject, values.Get("projectId"), input.Items)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		MarkedCount int64 `json:"markedCount"`
	}{MarkedCount: marked})
}

func (h *Handler) validateMemberNotificationSnapshots(raw []byte) error {
	if err := h.hooks.ValidateObjectProperties(raw, "items"); err != nil {
		return err
	}
	var body itemList[json.RawMessage]
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	for _, item := range body.Items {
		if err := h.hooks.ValidateObjectProperties(item, "id", "mergeCount"); err != nil {
			return err
		}
	}
	return nil
}
