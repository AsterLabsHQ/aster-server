package openplatform

import (
	"crypto/rand"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
)

func (h *Handler) eventCatalog(ctx kratoshttp.Context, _ openplatformbiz.EventActor, _ string) error {
	return ctx.JSON(http.StatusOK, itemList[openplatformbiz.EventType]{Items: openplatformbiz.EventCatalog()})
}

func (h *Handler) eventSubscriptions(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	projectIDs := ctx.Request().URL.Query()["projectId"]
	if len(projectIDs) != 1 || !h.hooks.ValidIdentifier(projectIDs[0]) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply one projectId")
	}
	items, err := h.service.EventSubscriptions(ctx, actor, projectIDs[0])
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []openplatformbiz.EventSubscription{}
	}
	return ctx.JSON(http.StatusOK, itemList[openplatformbiz.EventSubscription]{Items: items})
}

func (h *Handler) createEventSubscription(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	input, ok := readJSON[openplatformbiz.CreateEventSubscriptionInput](h, ctx)
	if !ok {
		return nil
	}
	if !h.hooks.ValidIdentifier(input.InstallationID) || !h.hooks.ValidIdentifier(input.ProjectID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply an installation ID and a project ID")
	}
	if input.EndpointURL != "" {
		if err := webhook.ValidateEndpoint(input.EndpointURL); err != nil {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_webhook_endpoint", "use a public HTTPS hostname on port 443 with no credentials, query or fragment")
		}
		if len(h.signingKey) == 0 {
			return h.writeError(ctx, http.StatusServiceUnavailable, "webhook_signing_unavailable", "webhook signing is not configured")
		}
		input.SigningSeed = make([]byte, 32)
		rand.Read(input.SigningSeed)
	}
	subscription, err := h.service.CreateEventSubscription(ctx, actor, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	result := struct {
		Subscription  openplatformbiz.EventSubscription `json:"subscription"`
		WebhookSecret string                            `json:"webhookSecret,omitempty"`
	}{Subscription: subscription}
	if input.EndpointURL != "" {
		result.WebhookSecret = webhook.FormatSecret(webhook.DeriveSecret(h.signingKey, subscription.ID, input.SigningSeed))
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) deleteEventSubscription(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	if err := h.service.DeleteEventSubscription(ctx, actor, ctx.Vars().Get("subscriptionId")); err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) subscriptionEvents(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	limit, cursor, ok := subscriptionPageInput(ctx.Request().URL.Query())
	if !ok {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply one limit of 1 to 100 and one opaque cursor")
	}
	page, err := h.service.EventSubscriptionEvents(ctx, actor, ctx.Vars().Get("subscriptionId"), openplatformbiz.EventFeedQuery{Limit: limit, Cursor: cursor})
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) subscriptionCheckpoint(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	checkpoint, err := h.service.EventSubscriptionCheckpoint(ctx, actor, ctx.Vars().Get("subscriptionId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, checkpoint)
}

func (h *Handler) verifySubscription(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	if len(h.signingKey) == 0 {
		return h.writeError(ctx, http.StatusServiceUnavailable, "webhook_signing_unavailable", "webhook signing is not configured")
	}
	prepared, err := h.service.PrepareWebhookVerification(ctx, actor, ctx.Vars().Get("subscriptionId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	secret := webhook.DeriveSecret(h.signingKey, prepared.SubscriptionID, prepared.SigningSeed)
	if h.hooks.WebhookVerifier == nil {
		return h.writeError(ctx, http.StatusServiceUnavailable, "webhook_signing_unavailable", "webhook verification is not configured")
	}
	if err := h.hooks.WebhookVerifier.Verify(ctx, prepared.EndpointURL, secret); err != nil {
		return h.writeError(ctx, http.StatusUnprocessableEntity, "webhook_verification_failed", "the HTTPS endpoint must return the challenge in a successful JSON response")
	}
	subscription, err := h.service.ActivateVerifiedWebhook(ctx, actor, prepared)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, subscription)
}

func (h *Handler) subscriptionDeliveries(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	limit, cursor, ok := subscriptionPageInput(ctx.Request().URL.Query())
	if !ok {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply one limit of 1 to 100 and one opaque cursor")
	}
	page, err := h.service.WebhookDeliveries(ctx, actor, ctx.Vars().Get("subscriptionId"), openplatformbiz.WebhookDeliveryQuery{Limit: limit, Cursor: cursor})
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) replaySubscriptionDelivery(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	vars := ctx.Vars()
	delivery, err := h.service.ReplayWebhookDelivery(ctx, actor, vars.Get("subscriptionId"), vars.Get("deliveryId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusAccepted, delivery)
}

func subscriptionPageInput(values url.Values) (int, string, bool) {
	cursor := values.Get("cursor")
	if len(values["limit"]) > 1 || len(values["cursor"]) > 1 || len(cursor) > 512 {
		return 0, "", false
	}
	if !values.Has("limit") {
		return 50, cursor, true
	}
	limit, err := strconv.Atoi(values.Get("limit"))
	return limit, cursor, err == nil && limit >= 1 && limit <= 100
}
