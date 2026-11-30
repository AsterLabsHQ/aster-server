package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listSpaceNotificationChannels(ctx kratoshttp.Context, actor store.Principal) error {
	if !notificationChannelQueryFree(ctx) {
		return nil
	}
	items, err := s.storage.ListSpaceNotificationChannels(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.NotificationChannel{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.NotificationChannel]{Items: items})
}

func (s service) getSpaceNotificationChannel(ctx kratoshttp.Context, actor store.Principal) error {
	if !notificationChannelQueryFree(ctx) {
		return nil
	}
	vars := ctx.Vars()
	channel, err := s.storage.GetSpaceNotificationChannel(ctx, actor, vars.Get("spaceId"), vars.Get("channelId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, channel)
}

func (s service) createSpaceNotificationChannel(ctx kratoshttp.Context, actor store.Principal) error {
	if !notificationChannelQueryFree(ctx) {
		return nil
	}
	input, ok := readJSONWithValidator[store.CreateNotificationChannelInput](ctx, maxJSONBody, validateCreateNotificationChannelJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.CreateSpaceNotificationChannel(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.notificationChannelWriteError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func validateCreateNotificationChannelJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "name", "kind", "endpointUrl", "enabled", "signingSecret"); err != nil {
		return err
	}
	var input struct {
		Kind          string          `json:"kind"`
		SigningSecret json.RawMessage `json:"signingSecret"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if input.Kind == "webhook" && input.SigningSecret != nil {
		return errors.New("signingSecret belongs to a Feishu channel")
	}
	return nil
}

func (s service) updateSpaceNotificationChannel(ctx kratoshttp.Context, actor store.Principal) error {
	if !notificationChannelQueryFree(ctx) {
		return nil
	}
	input, ok := readJSONWithValidator[store.UpdateNotificationChannelInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "expectedRevision", "name", "endpointUrl", "enabled", "signingSecret", "rotateWebhookSecret")
	})
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current channel revision")
	}
	vars := ctx.Vars()
	result, err := s.storage.UpdateSpaceNotificationChannel(ctx, actor, vars.Get("spaceId"), vars.Get("channelId"), input)
	if err != nil {
		return s.notificationChannelWriteError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) deleteSpaceNotificationChannel(ctx kratoshttp.Context, actor store.Principal) error {
	request := ctx.Request()
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current channel revision")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive channel revision")
	}
	if requestHasBody(request) {
		return writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a channel takes no request body")
	}
	vars := ctx.Vars()
	if err := s.storage.DeleteSpaceNotificationChannel(ctx, actor, vars.Get("spaceId"), vars.Get("channelId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) listProjectNotificationChannels(ctx kratoshttp.Context, actor store.Principal) error {
	if !notificationChannelQueryFree(ctx) {
		return nil
	}
	items, err := s.storage.ListProjectNotificationChannels(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.NotificationChannelChoice{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.NotificationChannelChoice]{Items: items})
}

func notificationChannelQueryFree(ctx kratoshttp.Context) bool {
	if ctx.Request().URL.RawQuery == "" {
		return true
	}
	_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "this notification channel operation takes no query parameters")
	return false
}

func (s service) notificationChannelWriteError(ctx kratoshttp.Context, requestID string, err error) error {
	var problem *store.Error
	if errors.As(err, &problem) && problem.Status == http.StatusServiceUnavailable {
		switch problem.Code {
		case "notification_channel_signing_unavailable", "notification_channel_link_unavailable":
			return writeError(ctx, problem.Status, problem.Code, problem.Message)
		}
	}
	return s.storeError(ctx, requestID, err)
}
