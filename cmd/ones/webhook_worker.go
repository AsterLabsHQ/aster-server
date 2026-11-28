package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/webhook"
)

func readWebhookSigningKey() ([]byte, error) {
	raw := os.Getenv("ONES_WEBHOOK_SIGNING_KEY")
	if raw == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil || len(key) != 32 {
		return nil, operatorInputError("ONES_WEBHOOK_SIGNING_KEY must be a base64 encoded 32-byte key")
	}
	return key, nil
}

func deliverEvents(data *store.Store) error {
	key, err := readWebhookSigningKey()
	if err != nil {
		return err
	}
	if len(key) == 0 {
		return errors.New("ONES_WEBHOOK_SIGNING_KEY is required to deliver events")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := webhook.NewClient()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
		job, err := data.LeaseWebhookDelivery(attempt)
		if err == nil && job != nil {
			err = sendWebhookDelivery(attempt, data, client, key, *job)
		}
		cancel()
		if err == nil && job != nil {
			continue
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("webhook delivery queue failed", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return nil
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
