package api

import (
	"net/http"
	"net/url"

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

func readMemberNotificationQuery(ctx kratoshttp.Context) (store.MemberNotificationQuery, bool) {
	var query store.MemberNotificationQuery
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid inbox query parameters")
		return query, false
	}
	for key, entries := range values {
		if len(entries) == 1 && (key == "unreadOnly" || key == "limit" || key == "cursor") {
			continue
		}
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated inbox query parameter")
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
	return store.MemberNotificationQuery{UnreadOnly: unreadOnly == "true", Limit: paging.Limit, Cursor: paging.Cursor}, true
}

func (s service) markMemberNotificationRead(ctx kratoshttp.Context, actor store.Principal) error {
	if !validateMemberNotificationReadRequest(ctx) {
		return nil
	}
	notification, err := s.storage.MarkMemberNotificationRead(ctx, actor, ctx.Vars().Get("notificationId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, notification)
}

func (s service) markAllMemberNotificationsRead(ctx kratoshttp.Context, actor store.Principal) error {
	if !validateMemberNotificationReadRequest(ctx) {
		return nil
	}
	marked, err := s.storage.MarkAllMemberNotificationsRead(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		MarkedCount int64 `json:"markedCount"`
	}{MarkedCount: marked})
}

func validateMemberNotificationReadRequest(ctx kratoshttp.Context) bool {
	request := ctx.Request()
	if request.URL.RawQuery != "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "marking notifications read takes no query parameters")
		return false
	}
	if !requestHasBody(request) {
		return true
	}
	_ = writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "marking notifications read takes no request body")
	return false
}
