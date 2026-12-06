package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ones.local/backend/internal/domain/openplatform"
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

func deliverEvents(db *sql.DB, platform *openplatform.Service, cfg platformconfig.Config) error {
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
	data := newStore(db, channelOption)
	client := webhook.NewClient()
	channelSender := store.NewNotificationChannelSender()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, attemptTimeout)
		webhookWorked, webhookErr := platform.DeliverNextWebhook(attempt, client, key)
		cancel()
		attempt, cancel = context.WithTimeout(ctx, attemptTimeout)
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
