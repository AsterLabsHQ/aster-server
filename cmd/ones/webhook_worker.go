package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	platformconfig "ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/webhook"
)

func readNotificationChannelOption(signingKey []byte, urlTemplate string) (store.StoreOption, error) {
	option, err := store.WithNotificationChannels(signingKey, urlTemplate)
	if err != nil {
		return nil, operatorInputError("ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE must be a trusted HTTPS URL template with projectId and workItemId")
	}
	return option, nil
}

func deliverEvents(db *sql.DB, cfg platformconfig.Config) error {
	key := cfg.Webhook.SigningKey.Bytes()
	if len(key) == 0 {
		return operatorInputError("ONES_WEBHOOK_SIGNING_KEY is required to deliver events")
	}
	channelOption, err := readNotificationChannelOption(key, cfg.Webhook.NotificationWorkItemURLTemplate)
	if err != nil {
		return err
	}
	attemptTimeout := cfg.Worker.AttemptTimeout
	if attemptTimeout <= 0 {
		attemptTimeout = 20 * time.Second
	}
	pollInterval := cfg.Worker.PollInterval
	if pollInterval <= 0 {
		pollInterval = time.Second
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	data := store.New(db, channelOption)
	client := webhook.NewClient()
	channelSender := store.NewNotificationChannelSender()
	for ctx.Err() == nil {
		webhookWorked, webhookErr := deliverNextWebhook(ctx, data, client, key, attemptTimeout)
		attempt, cancel := context.WithTimeout(ctx, attemptTimeout)
		channelWorked, channelErr := data.RunNextNotificationChannelDelivery(attempt, channelSender)
		cancel()
		if webhookErr == nil && channelErr == nil && (webhookWorked || channelWorked) {
			continue
		}
		if webhookErr != nil && ctx.Err() == nil {
			slog.Error("webhook delivery queue failed", "error_type", fmt.Sprintf("%T", webhookErr))
		}
		if channelErr != nil && ctx.Err() == nil {
			slog.Error("notification channel delivery queue failed", "error_type", fmt.Sprintf("%T", channelErr))
		}
		select {
		case <-ctx.Done():
		case <-time.After(pollInterval):
		}
	}
	return nil
}

func deliverNextWebhook(ctx context.Context, data *store.Store, client webhookSender, master []byte, attemptTimeout time.Duration) (bool, error) {
	attempt, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	job, err := data.LeaseWebhookDelivery(attempt)
	if err != nil || job == nil {
		return false, err
	}
	return true, sendWebhookDelivery(attempt, data, client, master, *job)
}

type webhookSender interface {
	Send(ctx context.Context, endpoint, deliveryID string, secret, payload []byte) (int, time.Duration, error)
}

func sendWebhookDelivery(ctx context.Context, data *store.Store, client webhookSender, master []byte, job store.WebhookJob) error {
	allowed, err := data.CheckWebhookDelivery(ctx, job)
	if err != nil || !allowed {
		return err
	}
	if len(job.SigningSeed) != 32 {
		return data.FinishWebhookDelivery(ctx, job, store.WebhookDeliveryResult{FailureReason: "signing_unavailable"})
	}
	payload, err := json.Marshal(job.Event)
	if err != nil {
		return data.FinishWebhookDelivery(ctx, job, store.WebhookDeliveryResult{FailureReason: "delivery_error"})
	}
	secret := webhook.DeriveSecret(master, job.SubscriptionID, job.SigningSeed)
	status, retryAfter, sendErr := client.Send(ctx, job.EndpointURL, job.ID, secret, payload)
	result := store.WebhookDeliveryResult{StatusCode: status, RetryAfter: retryAfter}
	if sendErr != nil {
		var networkError net.Error
		switch {
		case errors.Is(sendErr, webhook.ErrUnsafeEndpoint):
			result.FailureReason = "unsafe_endpoint"
		case errors.As(sendErr, &networkError) && networkError.Timeout():
			result.FailureReason = "timeout"
		default:
			result.FailureReason = "network_error"
		}
	}
	return data.FinishWebhookDelivery(ctx, job, result)
}
