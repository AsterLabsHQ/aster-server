package notification

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) listSpaceNotificationChannels(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if !h.notificationChannelQueryFree(ctx) {
		return nil
	}
	items, err := h.service.ListSpaceNotificationChannels(ctx, subject, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	if items == nil {
		items = []notificationbiz.NotificationChannel{}
	}
	return ctx.JSON(http.StatusOK, itemList[notificationbiz.NotificationChannel]{Items: items})
}

func (h *Handler) getSpaceNotificationChannel(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if !h.notificationChannelQueryFree(ctx) {
		return nil
	}
	vars := ctx.Vars()
	channel, err := h.service.GetSpaceNotificationChannel(ctx, subject, vars.Get("spaceId"), vars.Get("channelId"))
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, channel)
}

func (h *Handler) createSpaceNotificationChannel(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if !h.notificationChannelQueryFree(ctx) {
		return nil
	}
	input, ok := readJSON[notificationbiz.CreateNotificationChannelInput](h, ctx, h.validateCreateNotificationChannelJSON)
	if !ok {
		return nil
	}
	result, err := h.service.CreateSpaceNotificationChannel(ctx, subject, requestID, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.notificationChannelWriteError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) validateCreateNotificationChannelJSON(raw []byte) error {
	if err := h.hooks.ValidateObjectProperties(raw, "name", "kind", "endpointUrl", "enabled", "signingSecret"); err != nil {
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

func (h *Handler) updateSpaceNotificationChannel(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if !h.notificationChannelQueryFree(ctx) {
		return nil
	}
	input, ok := readJSON[notificationbiz.UpdateNotificationChannelInput](h, ctx, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "expectedRevision", "name", "endpointUrl", "enabled", "signingSecret", "rotateWebhookSecret")
	})
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current channel revision")
	}
	vars := ctx.Vars()
	result, err := h.service.UpdateSpaceNotificationChannel(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("channelId"), input)
	if err != nil {
		return h.notificationChannelWriteError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) deleteSpaceNotificationChannel(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	request := ctx.Request()
	query, err := routeauth.Query(ctx)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current channel revision")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive channel revision")
	}
	if h.hooks.RequestHasBody(request) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a channel takes no request body")
	}
	vars := ctx.Vars()
	if err := h.service.DeleteSpaceNotificationChannel(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("channelId"), revision); err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) listProjectNotificationChannels(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if !h.notificationChannelQueryFree(ctx) {
		return nil
	}
	items, err := h.service.ListProjectNotificationChannels(ctx, subject, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	if items == nil {
		items = []notificationbiz.NotificationChannelChoice{}
	}
	return ctx.JSON(http.StatusOK, itemList[notificationbiz.NotificationChannelChoice]{Items: items})
}

func (h *Handler) notificationChannelQueryFree(ctx kratoshttp.Context) bool {
	if ctx.Request().URL.RawQuery == "" {
		return true
	}
	_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "this notification channel operation takes no query parameters")
	return false
}

func (h *Handler) notificationChannelWriteError(ctx kratoshttp.Context, requestID string, err error) error {
	var problem *errs.Error
	if errors.As(err, &problem) && problem.Status == http.StatusServiceUnavailable {
		switch problem.Code {
		case "notification_channel_signing_unavailable", "notification_channel_link_unavailable":
			return h.hooks.WriteError(ctx, problem.Status, problem.Code, problem.Message)
		}
	}
	return h.hooks.HandleError(ctx, requestID, err)
}
