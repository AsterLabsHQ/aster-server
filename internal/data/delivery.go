package data

import (
	"context"
	"database/sql"

	"github.com/google/wire"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/kafkaevents"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// BrokerSet opens only the Kafka client requested by the selected command.
var BrokerSet = wire.NewSet(
	kafkaevents.NewPublisher, kafkaevents.NewConsumer,
	wire.Bind(new(eventbusbiz.Publisher), new(*kafkaevents.Publisher)),
)

func NewWebhookKey(cfg conf.Config) []byte { return cfg.Webhook.SigningKey.Bytes() }

func NewChannelConfig(cfg conf.Config, key []byte) (notification.ChannelConfig, error) {
	channels, err := notification.NewChannelConfig(key, cfg.Webhook.NotificationWorkItemURLTemplate)
	if err != nil {
		return notification.ChannelConfig{}, &conf.ValidationError{Role: cfg.Role, Issues: []conf.Issue{{
			EnvVar:  "ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE",
			Message: "ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE must be a trusted HTTPS URL template with projectId and workItemId",
		}}}
	}
	addresses := cfg.HTTP.TenantAddresses
	return channels.WithOrganizationOrigin(func(ctx context.Context, tx *sql.Tx, tenantID string) (string, error) {
		return identity.OrganizationOriginTx(ctx, tx, addresses, tenantID)
	}), nil
}

func NewNotificationRepo(tx *platformdb.TxManager, channels notification.ChannelConfig, items *workitem.Service) *notification.Service {
	return NewNotificationService(tx, channels, planning.LoadRegionalHolidayLookupTx, items.Pipeline())
}

var DeliverySet = wire.NewSet(
	wire.FieldsOf(new(*Resources), "Tx"),
	NewWebhookKey, NewChannelConfig, NewDeliveryChannels,
	openplatform.NewService, webhook.NewClient, notification.NewNotificationChannelSender,
	NewDeliveryQueues,
)

func NewDeliveryChannels(tx *platformdb.TxManager, channels notification.ChannelConfig) *notification.Service {
	return NewNotificationService(tx, channels, planning.LoadRegionalHolidayLookupTx, nil)
}

// NewDeliveryQueues constructs the senders without starting any polling.
func NewDeliveryQueues(platform *openplatform.Service, webhooks *webhook.Client, key []byte, channels *notification.Service, sender notification.NotificationChannelSender) ([]jobrunner.Queue, error) {
	if len(key) == 0 {
		return nil, &conf.ValidationError{Role: conf.RoleDeliverEvents, Issues: []conf.Issue{{
			EnvVar: "ONES_WEBHOOK_SIGNING_KEY", Message: "ONES_WEBHOOK_SIGNING_KEY is required to deliver events",
		}}}
	}
	return []jobrunner.Queue{
		{Name: string(jobs.WebhookDeliveryQueue), Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return platform.DeliverNextWebhook(ctx, webhooks, key)
		}},
		{Name: string(jobs.NotificationChannelDeliveryQueue), Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return channels.RunNextNotificationChannelDelivery(ctx, sender)
		}},
	}, nil
}
