package main

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/domain/planning"
	platformconfig "ones.local/backend/internal/platform/config"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/jobs"
	"ones.local/backend/internal/platform/webhook"
)

func readNotificationChannelConfig(signingKey []byte, urlTemplate string) (notification.ChannelConfig, error) {
	config, err := notification.NewChannelConfig(signingKey, urlTemplate)
	if err != nil {
		return notification.ChannelConfig{}, operatorInputError("ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE must be a trusted HTTPS URL template with projectId and workItemId")
	}
	return config, nil
}

func notificationOrganizationOrigin(addresses platformconfig.TenantAddresses) func(context.Context, *sql.Tx, string) (string, error) {
	return func(ctx context.Context, tx *sql.Tx, tenantID string) (string, error) {
		return identity.OrganizationOriginTx(ctx, tx, addresses, tenantID)
	}
}

func deliverEvents(ctx context.Context, db *sql.DB, platform *openplatform.Service, cfg platformconfig.Config) error {
	key := cfg.Webhook.SigningKey.Bytes()
	if len(key) == 0 {
		return operatorInputError("ONES_WEBHOOK_SIGNING_KEY is required to deliver events")
	}
	channelConfig, err := readNotificationChannelConfig(key, cfg.Webhook.NotificationWorkItemURLTemplate)
	if err != nil {
		return err
	}

	channelConfig = channelConfig.WithOrganizationOrigin(notificationOrganizationOrigin(cfg.HTTP.TenantAddresses))
	channels := api.NewNotificationService(platformdb.NewTxManager(db), channelConfig, planning.LoadRegionalHolidayLookupTx, nil)
	client := webhook.NewClient()
	channelSender := notification.NewNotificationChannelSender()
	group := jobs.Start(ctx, workerRunnerConfig(cfg.Worker),
		jobs.Queue{Name: string(jobs.WebhookDeliveryQueue), Parallelism: 4, Run: func(attempt context.Context) (bool, error) {
			return platform.DeliverNextWebhook(attempt, client, key)
		}},
		jobs.Queue{Name: string(jobs.NotificationChannelDeliveryQueue), Parallelism: 4, Run: func(attempt context.Context) (bool, error) {
			return channels.RunNextNotificationChannelDelivery(attempt, channelSender)
		}},
	)
	group.Wait()
	return nil
}
