package api

import (
	"crypto/rand"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/webhook"
)

func (s service) eventCatalog(ctx kratoshttp.Context, _ store.Principal) error {
	return ctx.JSON(http.StatusOK, itemList[store.EventType]{Items: store.EventCatalog()})
}

func (s service) eventSubscriptions(ctx kratoshttp.Context, actor store.Principal) error {
	projectIDs := ctx.Request().URL.Query()["projectId"]
	if len(projectIDs) != 1 || !validIdentifier(projectIDs[0]) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply one projectId")
	}
	items, err := s.storage.EventSubscriptions(ctx, actor, projectIDs[0])
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.EventSubscription{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.EventSubscription]{Items: items})
}

func (s service) createEventSubscription(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[store.CreateEventSubscriptionInput](ctx)
	if !ok {
		return nil
	}
	if !validIdentifier(input.InstallationID) || !validIdentifier(input.ProjectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply an installation ID and a project ID")
	}
	if input.EndpointURL != "" {
		if err := webhook.ValidateEndpoint(input.EndpointURL); err != nil {
			return writeError(ctx, http.StatusBadRequest, "invalid_webhook_endpoint", "use a public HTTPS hostname on port 443 with no credentials, query or fragment")
		}
		if len(s.webhookKey) == 0 {
			return writeError(ctx, http.StatusServiceUnavailable, "webhook_signing_unavailable", "webhook signing is not configured")
		}
		input.SigningSeed = make([]byte, 32)
		rand.Read(input.SigningSeed)
	}
	subscription, err := s.storage.CreateEventSubscription(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	result := struct {
		Subscription  store.EventSubscription `json:"subscription"`
		WebhookSecret string                  `json:"webhookSecret,omitempty"`
	}{Subscription: subscription}
	if input.EndpointURL != "" {
		result.WebhookSecret = webhook.FormatSecret(webhook.DeriveSecret(s.webhookKey, subscription.ID, input.SigningSeed))
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (s service) deleteEventSubscription(ctx kratoshttp.Context, actor store.Principal) error {
	if err := s.storage.DeleteEventSubscription(ctx, actor, ctx.Vars().Get("subscriptionId")); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) subscriptionEvents(ctx kratoshttp.Context, actor store.Principal) error {
	limit, cursor, ok := subscriptionPageInput(ctx.Request().URL.Query())
	if !ok {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply one limit of 1 to 100 and one opaque cursor")
	}
	page, err := s.storage.EventSubscriptionEvents(ctx, actor, ctx.Vars().Get("subscriptionId"), store.EventFeedQuery{Limit: limit, Cursor: cursor})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) subscriptionCheckpoint(ctx kratoshttp.Context, actor store.Principal) error {
	checkpoint, err := s.storage.EventSubscriptionCheckpoint(ctx, actor, ctx.Vars().Get("subscriptionId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, checkpoint)
}

func (s service) verifySubscription(ctx kratoshttp.Context, actor store.Principal) error {
	if len(s.webhookKey) == 0 {
		return writeError(ctx, http.StatusServiceUnavailable, "webhook_signing_unavailable", "webhook signing is not configured")
	}
	prepared, err := s.storage.PrepareWebhookVerification(ctx, actor, ctx.Vars().Get("subscriptionId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	secret := webhook.DeriveSecret(s.webhookKey, prepared.SubscriptionID, prepared.SigningSeed)
	if err := s.webhookClient.Verify(ctx, prepared.EndpointURL, secret); err != nil {
		return writeError(ctx, http.StatusUnprocessableEntity, "webhook_verification_failed", "the HTTPS endpoint must return the challenge in a successful JSON response")
	}
	subscription, err := s.storage.ActivateVerifiedWebhook(ctx, actor, prepared)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, subscription)
}

func (s service) subscriptionDeliveries(ctx kratoshttp.Context, actor store.Principal) error {
	limit, cursor, ok := subscriptionPageInput(ctx.Request().URL.Query())
	if !ok {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply one limit of 1 to 100 and one opaque cursor")
	}
	page, err := s.storage.WebhookDeliveries(ctx, actor, ctx.Vars().Get("subscriptionId"), store.WebhookDeliveryQuery{Limit: limit, Cursor: cursor})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) replaySubscriptionDelivery(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	delivery, err := s.storage.ReplayWebhookDelivery(ctx, actor, vars.Get("subscriptionId"), vars.Get("deliveryId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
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
