package api

import (
	"net/http"
	"net/url"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) memberNotifications(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readMemberNotificationQuery(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.MemberNotifications(ctx, actor, query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.MemberNotification{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) memberMetricDigest(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "metric digest reads do not accept query parameters")
	}
	content, err := s.storage.MemberMetricDigest(ctx, actor, ctx.Vars().Get("notificationId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, content)
}

func readMemberNotificationQuery(ctx kratoshttp.Context) (store.MemberNotificationQuery, bool) {
	var query store.MemberNotificationQuery
	values, ok := readMemberNotificationFilters(ctx, "projectId", "kind", "limit", "cursor", "unreadOnly")
	if !ok {
		return query, false
	}
	paging, ok := readRecordPageValues(ctx, values, 512)
	if !ok {
		return query, false
	}
	if values.Has("cursor") && paging.Cursor == "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous inbox page")
		return query, false
	}
	unreadOnly := values.Get("unreadOnly")
	if values.Has("unreadOnly") && unreadOnly != "true" && unreadOnly != "false" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unreadOnly must be true or false")
		return query, false
	}
	return store.MemberNotificationQuery{
		ProjectID: values.Get("projectId"), Kind: values.Get("kind"), UnreadOnly: unreadOnly == "true",
		Limit: paging.Limit, Cursor: paging.Cursor,
	}, true
}

func readMemberNotificationFilters(ctx kratoshttp.Context, allowed ...string) (url.Values, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid inbox query parameters")
		return nil, false
	}
	for key, entries := range values {
		if len(entries) != 1 || !slices.Contains(allowed, key) {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated inbox query parameter")
			return nil, false
		}
	}
	if values.Has("projectId") && !validIdentifier(values.Get("projectId")) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a valid project identifier")
		return nil, false
	}
	if values.Has("kind") && !store.ValidMemberNotificationKind(values.Get("kind")) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a supported notification kind")
		return nil, false
	}
	return values, true
}

func (s service) countUnreadMemberNotifications(ctx kratoshttp.Context, actor store.Principal) error {
	values, ok := readMemberNotificationFilters(ctx, "projectId", "kind")
	if !ok {
		return nil
	}
	count, err := s.storage.CountUnreadMemberNotifications(ctx, actor, values.Get("projectId"), values.Get("kind"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		UnreadCount int64 `json:"unreadCount"`
	}{UnreadCount: count})
}

func (s service) markMemberNotificationRead(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "marking this notification read takes no query parameters")
	}
	if !validateMemberNotificationReadBody(ctx) {
		return nil
	}
	notification, err := s.storage.MarkMemberNotificationRead(ctx, actor, ctx.Vars().Get("notificationId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, notification)
}

func (s service) markAllMemberNotificationsRead(ctx kratoshttp.Context, actor store.Principal) error {
	values, ok := readMemberNotificationFilters(ctx, "projectId")
	if !ok || !validateMemberNotificationReadBody(ctx) {
		return nil
	}
	marked, err := s.storage.MarkAllMemberNotificationsRead(ctx, actor, values.Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		MarkedCount int64 `json:"markedCount"`
	}{MarkedCount: marked})
}

func validateMemberNotificationReadBody(ctx kratoshttp.Context) bool {
	if !requestHasBody(ctx.Request()) {
		return true
	}
	_ = writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "marking notifications read takes no request body")
	return false
}
